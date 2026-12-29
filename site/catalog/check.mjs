import assert from 'node:assert/strict';
import * as catalog from './index.mjs';
import { extract, readRelease } from './source.mjs';

function same(label, actual, expected) {
  const missing = expected.filter(x => !actual.includes(x));
  const stale = actual.filter(x => !expected.includes(x));
  const duplicate = actual.filter((x, i) => actual.indexOf(x) !== i);
  assert(!missing.length && !stale.length && !duplicate.length,
    `${label}: missing [${missing}], obsolete [${stale}], duplicate [${duplicate}]`);
}

function text(row, fields, label) {
  for (const field of fields) assert(typeof row[field] === 'string' && row[field].trim(), `${label}: missing ${field}`);
}

function schemaFor(name) {
  if (name === 'help' || name === 'skill help') return null;
  const [group] = name.split(' ');
  return ['skill', 'bypass', 'hook'].includes(group) ? group : name.replaceAll(' ', '-');
}

function checkFlags(command, flags, expected, defaults) {
  const names = [];
  for (const flag of flags) {
    const label = `${command} ${flag.name}`;
    text(flag, ['name', 'default', 'effect'], label);
    assert.equal(typeof flag.value, 'string', label);
    assert.equal(typeof flag.inline, 'boolean', label);
    if (defaults[label]) assert.equal(flag.default, defaults[label], `${label} default`);
    for (const name of [flag.name, ...flag.aliases]) {
      names.push(name);
      if (flag.inline) names.push(`${name}=`);
    }
  }
  same(`${command} flags`, names, expected);
}

// Parse the guide's simple argv notation only. Never execute commands from a product commit.
export function checkInvocation({ commands, globalFlags }, example, schema, expected) {
  const label = `${expected ?? schema} example: ${example}`;
  const words = example.split(' ');
  assert.equal(words.shift(), 'arboveil', label);
  const seen = new Set();
  function option(flags) {
    const word = words.shift();
    const flag = flags.find(f => [f.name, ...f.aliases].includes(word));
    assert(flag, `${label}: unknown option ${word}`);
    seen.add(flag.name);
    if (flag.value) {
      const value = words.shift();
      assert(value && !value.startsWith('--'), `${label}: missing ${word} value`);
      if (flag.value === 'count') assert(/^\d+$/.test(value) && (word === '--keep' || Number(value) > 0), `${label}: invalid count`);
    }
  }
  while (globalFlags.some(f => [f.name, ...f.aliases].includes(words[0]))) option(globalFlags);
  const invocation = words.join(' ');
  const [match] = commands.flatMap(row => [row.name, ...row.aliases].map(name => ({ name, row })))
    .filter(({ name }) => invocation === name || invocation.startsWith(`${name} `))
    .sort((a, b) => b.name.length - a.name.length);
  assert(match, label);
  const { row, name } = match;
  if (expected) assert.equal(row.name, expected, label);
  if (schema !== undefined && schema !== 'error') assert.equal(row.schema, schema, label);
  words.splice(0, name.split(' ').length);
  const flags = [...globalFlags, ...row.flags];
  const args = [];
  while (words.length) {
    const word = words[0];
    if (word === '--' && row.name === 'exec') {
      words.shift();
      assert(words.length, `${label}: missing child`);
      args.push(...words);
      break;
    }
    if (!word.startsWith('-')) {
      args.push(words.shift());
      if (row.name === 'exec') break;
    } else option(flags);
  }
  for (const flag of flags) if (flag.default === 'required') assert(seen.has(flag.name), `${label}: requires ${flag.name}`);
  if (row.schema) assert(seen.has('--json'), `${label}: expected --json`);
  if (['wt new', 'wt rm'].includes(row.name)) assert.equal(args.length, 1, label);
  else if (row.name === 'exec') assert(args.length, label);
  else if (['logs', 'hook worktree-remove'].includes(row.name)) assert(args.length <= 1, label);
  else if (row.name === 'hook post-checkout') assert(args.length === 3 && ['0', '1'].includes(args[2]), label);
  else assert.equal(args.length, 0, label);
}

function checkSettingExample(row) {
  const label = `${row.key} example`;
  const key = row.key.replace('<name>', 'web');
  if (row.type === 'table') return assert.equal(row.example, `[${key}]`, label);
  assert(row.example.startsWith(`${key} = `), label);
  const value = row.example.slice(key.length + 3);
  // Only the literal subset used here: single-entry inline tables, arrays of
  // strings, strings, integers and booleans. This is not a general TOML reader.
  const literal = row.type.endsWith(' map') ? value.match(/^\{ [\w-]+ = (.*) \}$/)?.[1] : value;
  const type = row.type.replace(' map', '');
  const parsed = JSON.parse(literal);
  if (type === 'string[]') assert(Array.isArray(parsed) && parsed.every(s => typeof s === 'string'), label);
  else if (type === 'integer') assert(Number.isSafeInteger(parsed), label);
  else assert.equal(typeof parsed, type, label);
}

function compareReleases(delta, before, after) {
  assert.equal(delta.from, before.tag);
  assert.equal(delta.to, after.tag);
  for (const [field, kind] of [['Commands', 'commands'], ['Settings', 'settings']]) {
    same(`added ${kind}`, delta[`added${field}`], Object.keys(after[kind]).filter(k => !Object.hasOwn(before[kind], k)));
    same(`removed ${kind}`, delta[`removed${field}`], Object.keys(before[kind]).filter(k => !Object.hasOwn(after[kind], k)));
  }
  const added = new Set(), removed = new Set();
  const changed = new Set();
  for (const [name, old] of Object.entries(before.commands)) {
    const current = after.commands[name];
    if (!current) continue;
    same(`${name} prior aliases`, current.aliases, old.aliases);
    if (old.body !== current.body) changed.add(name);
    const group = name.split(' ')[0];
    for (const [a, b, set] of [[current, old, added], [old, current, removed]]) {
      for (const flag of a.flags) if (!flag.endsWith('=') && !b.flags.includes(flag)) set.add(`${group} ${flag}`);
    }
  }
  // Global flags are parsed ahead of every command, though not every command acts on each, so
  // their delta is declared under 'global'.
  // A flag in both releases must also keep the same spellings.
  const base = flag => flag.replace(/=.*/, '');
  const [oldBases, newBases] = [before, after].map(release => release.flags.map(base));
  for (const flag of after.flags) if (!flag.endsWith('=') && !oldBases.includes(flag)) added.add(`global ${flag}`);
  for (const flag of before.flags) if (!flag.endsWith('=') && !newBases.includes(flag)) removed.add(`global ${flag}`);
  same('prior global flags', after.flags.filter(f => oldBases.includes(base(f))), before.flags.filter(f => newBases.includes(base(f))));
  const flatten = obj => Object.entries(obj).flatMap(([group, flags]) => flags.map(f => `${group} ${f}`));
  same('added flags', flatten(delta.addedFlags), [...added]);
  same('removed flags', flatten(delta.removedFlags), [...removed]);
  for (const key of ['global', 'error']) if (before[key] !== after[key]) changed.add(key);
  for (const name of Object.keys(before.settings)) {
    if (before.settings[name] !== after.settings[name] || before.defaults[name] !== after.defaults[name]) changed.add(name);
  }
  // Setup bypass and execution refusal happen before the command handlers.
  if (after.tag === 'v0.2.0') {
    for (const name of ['init', 'integrate', 'hydrate', 'up', 'exec', 'wt new']) changed.add(name);
  }
  for (const name of changed) text(delta.behavior, [name], 'Undocumented behavior change');
  for (const name of Object.keys(delta.behavior)) {
    assert(['global', 'error'].includes(name) || Object.hasOwn(after.commands, name) || Object.hasOwn(after.settings, name), `Obsolete behavior note: ${name}`);
    text(delta.behavior, [name], 'Behavior note');
  }
}

export function checkCatalog(data = catalog, previous = readRelease('v0.1.0'), current = readRelease('v0.2.0')) {
  const before = extract(previous), after = extract(current);
  const { commands, settings, globalFlags, delta, errorSchema } = data;
  same('commands', commands.map(c => c.name), Object.keys(after.commands));
  same('TOML settings', settings.map(s => s.key), Object.keys(after.settings));
  checkFlags('global', globalFlags, after.flags, after.defaults);
  assert.equal(errorSchema, 'error');
  for (const release of [before, after]) {
    const schemas = Object.keys(release.commands).map(schemaFor).filter(Boolean);
    same(`${release.tag} schema files`, release.schemas, [...new Set([errorSchema, ...schemas])]);
    same(`${release.tag} special aliases`, ['help', 'version'].flatMap(k => release.commands[k].aliases), release.globalAliases);
  }
  for (const row of commands) {
    const parser = after.commands[row.name];
    text(row, ['usage', 'effect', 'exit', 'example', 'guide'], row.name);
    assert.equal(row.schema, schemaFor(row.name), `${row.name} schema mapping`);
    same(`${row.name} aliases`, row.aliases, parser.aliases);
    checkFlags(row.name, row.flags, parser.flags, after.defaults);
    checkInvocation(data, row.example, row.schema, row.name);
  }
  for (const row of settings) {
    text(row, ['default', 'effect', 'example', 'guide'], row.key);
    assert.equal(row.type, after.settings[row.key], `${row.key} type`);
    if (after.defaults[row.key]) assert.equal(row.default, after.defaults[row.key], `${row.key} default`);
    checkSettingExample(row);
  }
  compareReleases(delta, before, after);
  return { from: before.tag, to: after.tag, commands: commands.length, settings: settings.length,
    globalFlags: globalFlags.length, schemas: [before.schemas.length, after.schemas.length], addedCommands: delta.addedCommands };
}

if (import.meta.main) console.log(JSON.stringify(checkCatalog(), null, 2));
