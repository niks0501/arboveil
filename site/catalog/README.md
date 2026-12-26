# Tagged CLI and TOML reference

From `site/`, use Node 24 and a Git checkout with both release tags and their objects. No npm or Go dependencies are needed.

```sh
node catalog/check.mjs
node --test catalog/catalog.test.mjs
```

Import `commands`, `globalFlags`, `settings`, `errorSchema`, `pins` and `delta` from `./catalog/index.mjs` for rendering. This is plain data; importing it does not start Git. Run `checkCatalog()` from `./catalog/check.mjs` at build time or run the first command above.

## Unreleased doctor option

Current source: `arboveil doctor [--parallel] [--json]`. The opt-in switch adds `parallel_config` and advisory service checks to the existing doctor report. See [troubleshooting](../../README.md#troubleshooting-parallel-previews) for names, effects and compatibility. Include this switch in the next applicable edition, not the pinned v0.2.0 catalog.

## Unreleased setup reuse

In the first edition with content checks, remove “Use fresh dependencies after changes that preserve file stamps.” from `deps.lockfiles`. Explain that warm hydration compares exact bytes of watched lockfiles, the dependency manifest and each environment source, example, template and generated copy. Environment fingerprints stay in memory. Watching an adjacent lockfile does not select an installer. Keep the tagged catalog unchanged.

## Reference data

- `pins` maps each tag to its reviewed full commit ID. Use those IDs for original source links. The guide data covers `v0.2.0` only.
- `commands[]`: schema mappings describe JSON command responses, not host-native output. Shared errors use `errorSchema`; failing doctor reports and child exit reports use their command schema.
- `globalFlags[]` and each command’s `flags[]`: skill uses Go’s flag parser, so its boolean switches also allow explicit `=true` or `=false`; `--global` must be true. Global flags can precede or follow the command until `--`; tokens after it belong to the child for `exec`.
- `settings[]`: `default` is display text for an omitted key **when loading**; `init` can write different values. Do not concatenate `example` fragments: parent tables overlap and individual services may need additional keys.
- Both arrays use `guide` as a topic ID for the renderer to resolve within the current version: `install`, `quickstart`, `routing`, `isolation`, `dependencies`, `lifecycle`, `agents`, `troubleshooting`. Display `effect` with `example`; separate destructive operations from setup instructions. Examples are not automated actions.

## Comparison and coverage

`delta` holds reference differences between consecutive tags, not counts of release changes or a historical guide. Flags added to or removed from the shared parser are listed under `global`. Every command accepts them, but not all act on them: the checkout guards are not checked for help, version or skill.

The extractor targets the syntax in the reviewed releases, including the helpers that parse `exec`, `gc --db` and the read filters, not arbitrary Go. Review new parser forms, flag semantics, defaults, helper and runtime changes manually before adding a pin. Example checks cover the simple command arguments and TOML literal forms used here, not execution or a full TOML parse. The site build owns guide links and result examples; the Go schema tests cover real CLI output.
