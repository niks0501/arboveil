# Tagged CLI and TOML reference

From `site/`, use Node 24 and a Git checkout with both release tags and their objects. No npm or Go dependencies are needed.

```sh
node catalog/check.mjs
node --test catalog/catalog.test.mjs
```

Import `commands`, `globalFlags`, `settings`, `errorSchema`, `pins` and `delta` from `./catalog/index.mjs` for rendering. This is plain data; importing it does not start Git. Run `checkCatalog()` from `./catalog/check.mjs` at build time or run the first command above. It throws on mismatch and returns a summary (`from`, `to`, counts `commands`, `settings`, `globalFlags`, schema file counts `schemas` in release order, and the `addedCommands` list).

## Unreleased doctor option

Current source: `arboveil doctor [--parallel] [--json]`. The opt-in switch adds `parallel_config` and advisory service checks to the existing doctor report. See [troubleshooting](../../README.md#troubleshooting-parallel-previews) for names, effects and compatibility. Include this switch in the next applicable edition, not the pinned v0.2.0 catalog.

## Reference data

- `pins` maps each tag to its reviewed full commit ID. Use those IDs for original source links. The guide data covers `v0.2.0` only.
- `commands[]`: `name` is the canonical command path without `arboveil`; `aliases` lists alternative paths in full. `usage` is the invocation pattern, `effect` describes behavior and caveats, `exit` describes exit status, and `example` is a single invocation. `flags` lists local options. `schema` is the file stem in `docs/schemas/<stem>.schema.json`, or `null` for text-only help. Several operations share a schema. The mapping describes JSON command responses, not host-native output. Shared errors use `errorSchema` (`error`); failing doctor reports and child exit reports use their command schema.
- `globalFlags[]` and each command’s `flags[]`: `name` and `aliases` include dashes. `value` is the argument label, empty for a switch. `inline` indicates whether a **value argument** also accepts `=value`. Skill uses Go’s flag parser, so its boolean switches also allow explicit `=true` or `=false`; `--global` must be true. `default` is display text, including required or conditional cases. `effect` explains scope and exceptions. Global flags can precede or follow the command until `--`; tokens after it belong to the child for `exec`.
- `settings[]`: `key` is the dotted path (`<name>` is a service name), `type` describes the TOML value or table, `default` is display text for an omitted key **when loading**, `effect` explains behavior, and `example` is a separate TOML fragment at document root. `init` can write different values. Do not concatenate the fragments: parent tables overlap and individual services may need additional keys.
- Both arrays use `guide` as a topic ID for the renderer to resolve within the current version: `install`, `quickstart`, `routing`, `isolation`, `dependencies`, `lifecycle`, `agents`, `troubleshooting`. Display `effect` with `example`; separate destructive operations from setup instructions. Examples are not automated actions.

## Comparison and coverage

`delta.from` and `delta.to` identify consecutive tags. `addedCommands` and `removedCommands` list canonical paths, including help. `addedFlags` and `removedFlags` map existing command groups to changed spellings (including aliases, excluding duplicate `=value` forms). Flags on entirely new commands live on those entries. `addedSettings` and `removedSettings` list dotted keys. `behavior` maps command names, settings, `global` or `error` to reviewed impact notes, including changes without new options. These are reference differences, not counts of release changes or a historical guide.

The checker verifies both tags before reading the pinned blobs with `git show`. It extracts literal Go dispatch, nested actions, aliases, parser spellings, selected numeric and configuration defaults, and recursively follows the `Config` struct’s TOML tags. It checks schema coverage and per-command mappings, catalog example shapes, the comparison inventory, and behavior notes for changed handlers and bypass paths. Tests also mutate the extracted inputs and reference data independently.

The extractor targets the syntax in these two releases, not arbitrary Go. Review new parser forms, flag semantics, defaults, helper and runtime changes manually before adding a pin. Example checks cover the simple command arguments and TOML literal forms used here, not execution or a full TOML parse. The site build owns guide links and result examples; the Go schema tests cover real CLI output.
