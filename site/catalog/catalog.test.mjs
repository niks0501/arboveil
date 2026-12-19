import assert from 'node:assert/strict';
import test from 'node:test';
import { commands, delta, errorSchema, globalFlags, settings } from './index.mjs';
import { checkCatalog } from './check.mjs';
import { readRelease } from './source.mjs';

const previous = readRelease('v0.1.0');
const current = readRelease('v0.2.0');
const catalog = { commands, delta, errorSchema, globalFlags, settings };
const command = (data, name) => data.commands.find(row => row.name === name);

test('both release inventories reconcile with the reviewed catalog', () => {
  const result = checkCatalog(catalog, previous, current);
  assert.deepEqual(result.schemas, [24, 26]);
  assert.equal(result.commands, 34);
  assert.equal(result.settings, 41);
  assert.equal(result.addedCommands.length, 8);
  assert.equal(command(catalog, 'trace').flags.find(f => f.name === '--limit').default, '50');
  assert.deepEqual(commands.filter(c => c.schema === 'skill').map(c => c.name).sort(),
    ['skill install', 'skill status', 'skill uninstall', 'skill update']);
});

test('does not use an arbitrary revision as a release', () => {
  assert.throws(() => readRelease('main'), /Unreviewed catalog release/);
});

for (const [name, mutate, error] of [
  ['missing command', d => d.commands.splice(d.commands.indexOf(command(d, 'version')), 1), /commands: missing \[version\]/],
  ['missing schema mapping', d => delete command(d, 'skill update').schema, /skill update schema mapping/],
  ['swapped schema with full file coverage', d => {
    command(d, 'up').schema = 'down';
    command(d, 'down').schema = 'up';
  }, /up schema mapping/],
  ['obsolete flag', d => command(d, 'up').flags[0].name = '--reload', /up flags: .*obsolete \[--reload\]/],
  ['undocumented global flag', d => d.globalFlags.pop(), /global flags: missing \[--config/],
  ['stale default', d => command(d, 'trace').flags[1].default = '5', /trace --limit default/],
  ['omitted alias', d => command(d, 'wt rm').aliases.pop(), /wt rm aliases: missing \[wt delete\]/],
  ['missing exit advice', d => command(d, 'doctor').exit = ' ', /doctor: missing exit/],
  ['invalid command example', d => command(d, 'trace').example = 'arboveil trace --limit -1 --json', /invalid count/],
  ['missing required example option', d => command(d, 'skill status').example = 'arboveil skill status --json', /requires --global/],
  ['wrong TOML example type', d => d.settings.find(s => s.key === 'proxy.port').example = 'proxy.port = "1355"', /proxy.port example/],
  ['missing nested key', d => d.settings = d.settings.filter(s => s.key !== 'services.<name>.ready'), /missing \[services.<name>.ready\]/],
  ['missing comparison flag', d => d.delta.addedFlags.integrate.shift(), /added flags: missing \[integrate --startup\]/],
  ['unreviewed preflight change', d => delete d.delta.behavior.up, /Undocumented behavior change: missing up/],
  ['unreviewed handler change', d => delete d.delta.behavior.trace, /Undocumented behavior change: missing trace/],
]) {
  test(`reject ${name}`, () => {
    const data = structuredClone(catalog);
    mutate(data);
    assert.throws(() => checkCatalog(data, previous, current), error);
  });
}

for (const [name, file, oldText, newText, error] of [
  ['dispatch', 'cli', 'case "down":\n\t\tcmdErr', 'case "stop":\n\t\tcmdErr', /commands: missing \[stop\]/],
  ['worktree aliases', 'cli', 'case "rm", "remove", "delete":', 'case "rm", "remove", "drop":', /wt rm aliases: missing \[wt drop\]/],
  ['parser despite unchanged help', 'cli', 'args[i] == "--errors"', 'args[i] == "--failures"', /trace flags: missing \[--failures\]/],
  ['inline spelling', 'cli', 'strings.HasPrefix(args[i], "--limit=")', 'false', /obsolete \[--limit=\]/],
  ['Go flag set', 'cli', 'fs.Bool("dry-run"', 'fs.Bool("preview"', /skill status flags: missing \[-preview,--preview\]/],
  ['Go defaults', 'cli', 'limit := 50', 'limit := 40', /trace --limit default/],
  ['changed behavior without new flags', 'cli', 'client.Down(ctx, wt.WorktreePath)', 'client.Other(ctx, wt.WorktreePath)', /Undocumented behavior change: missing down/],
  ['TOML tag', 'config', 'toml:"post_hydrate,omitempty"', 'toml:"after_setup,omitempty"', /missing \[hooks.after_setup\]/],
  ['TOML type', 'config', 'Port int `toml:', 'Port string `toml:', /proxy.port type/],
]) {
  test(`detect source drift in ${name}`, () => {
    const changed = { ...current, [file]: current[file].replace(oldText, newText) };
    assert.throws(() => checkCatalog(catalog, previous, changed), error);
  });
}

test('reject unmatched schema in the historical tag', () => {
  const extra = { ...previous, schemas: [...previous.schemas, 'extra'] };
  assert.throws(() => checkCatalog(catalog, extra, current), /v0.1.0 schema files: .*obsolete \[extra\]/);
});
