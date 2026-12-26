import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { commands, delta, errorSchema, globalFlags, settings } from './index.mjs';
import { checkCatalog } from './check.mjs';
import { readRelease, readSource } from './source.mjs';
import review from '../automation/review.json' with { type: 'json' };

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

// The v0.3.0 edition is reviewed against its product commit before any tag
// exists. A missing or stale entry must fail.
const candidate = '3259d20953df47573a384e9efed9a23014962911';
const older = readRelease('v0.2.2', { 'v0.2.2': review.releases['v0.2.2'].sha });
const next = readSource('v0.3.0', candidate);
const edition = JSON.parse(readFileSync(new URL('../editions/v0.3.0.json', import.meta.url), 'utf8'),
  (_, value) => typeof value === 'string' ? value.replaceAll('$RELEASE_COMMIT', candidate) : value);
const flagNames = name => command(edition, name).flags.map(f => f.name);
const without = (name, flag) => d => command(d, name).flags = command(d, name).flags.filter(f => f.name !== flag);

test('the v0.3.0 catalog covers the flags its helper functions parse', () => {
  assert.equal(checkCatalog(edition, older, next).to, 'v0.3.0');
  assert.deepEqual(flagNames('exec'),
    ['--timeout', '--service', '--port', '--no-hydrate', '--max-output-bytes', '--full-output']);
  assert.ok(['--db', '--keep-templates'].every(flag => flagNames('gc').includes(flag)));
  assert.ok(['--since', '--grep', '--service', '--path', '--status', '--wait'].every(flag => flagNames('trace').includes(flag)));
  assert.deepEqual(edition.delta.addedFlags.global, ['--compact', '-c', '--linked-only', '--expect-env']);
});

for (const [name, mutate, error] of [
  ['missing exec flag', without('exec', '--full-output'), /exec flags: missing \[--full-output\]/],
  ['stale exec default', d => command(d, 'exec').flags.find(f => f.name === '--max-output-bytes').default = '65536', /exec --max-output-bytes default/],
  ['missing database cleanup flag', without('gc', '--keep-templates'), /gc flags: missing \[--keep-templates/],
  ['missing waiting read flag', without('inbox', '--wait'), /inbox flags: missing \[--wait/],
  ['filter a command refuses', d => command(d, 'inbox').flags.push({ ...command(d, 'trace').flags.find(f => f.name === '--status') }), /inbox flags: .*obsolete \[--status/],
  ['missing global flag change', d => delete d.delta.addedFlags.global, /added flags: missing \[[^\]]*global --compact/],
  ['stale global flag change', d => d.delta.addedFlags.global.push('--json'), /added flags: .*obsolete \[global --json\]/],
]) {
  test(`reject ${name} in v0.3.0`, () => {
    const data = structuredClone(edition);
    mutate(data);
    assert.throws(() => checkCatalog(data, older, next), error);
  });
}

for (const [name, oldText, newText, error] of [
  ['new exec flag', 'case "--full-output":\n\t\t\to.maxOutput = 0', 'case "--full-output", "--all-output":\n\t\t\to.maxOutput = 0', /exec flags: missing \[--all-output/],
  // A rejection that names a flag does not make the parser accept it.
  ['exec flag only rejected', 'case "--no-hydrate":\n\t\t\to.noHydrate = true\n\t\t', '', /exec flags: .*obsolete \[--no-hydrate/],
  ['unreadable exec parser', 'switch name {', 'switch flag := name; flag {', /exec flag switch/],
  ['unreadable read filters', '!slices.Contains([]string{', '!slices.Contains(filterNames(', /filter names/],
  ['changed filter list', 'takeFilters("inbox", args, "--since", "--grep", "--path", "--wait")', 'takeFilters("inbox", args, "--since", "--grep", "--wait")', /inbox flags: .*obsolete \[--path/],
]) {
  test(`detect source drift in ${name}`, () => {
    assert.ok(next.cli.includes(oldText), `the fixture no longer reads ${oldText}`);
    const changed = { ...next, cli: next.cli.replace(oldText, newText) };
    assert.throws(() => checkCatalog(edition, older, changed), error);
  });
}
