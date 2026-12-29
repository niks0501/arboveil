import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { pins as catalogPins } from './index.mjs';

const cwd = fileURLToPath(new URL('../../', import.meta.url));
const git = (...args) => execFileSync('git', ['--no-replace-objects', ...args], { cwd, encoding: 'utf8', windowsHide: true });

export function readRelease(tag, pins = catalogPins) {
  if (!Object.hasOwn(pins, tag)) throw new Error(`Unreviewed catalog release: ${tag}`);
  const sha = git('rev-parse', '--verify', `refs/tags/${tag}^{commit}`).trim();
  if (sha !== pins[tag]) throw new Error(`${tag} moved: expected ${pins[tag]}, found ${sha}`);
  return readSource(tag, sha);
}

// An edition is reviewed against its commit before that commit has a tag.
export function readSource(tag, sha) {
  const files = git('ls-tree', '-r', '--name-only', sha, '--', 'internal/cli', 'docs/schemas').trim().split('\n');
  const show = path => git('show', `${sha}:${path}`);
  const cli = files.filter(path => path.endsWith('.go') && !path.endsWith('_test.go')).map(show).join('\n');
  const schemas = files.flatMap(path => path.match(/^docs\/schemas\/([^/]+)\.schema\.json$/)?.slice(1) ?? []);
  return { tag, cli, config: show('internal/config/config.go'), schemas };
}

function required(text, pattern, label) {
  const match = text.match(pattern);
  if (!match) throw new Error(`Unrecognized tagged Go source: ${label}`);
  return match[1];
}

// These release parsers use literal switches and one Go flag.FlagSet. Restrict
// the scan to the actual command bodies: usage text also contains stale flags.
const literals = text => [...text.matchAll(/"([^"\n]*)"/g)].map(m => m[1]).filter(Boolean);
const cases = (body, key) => {
  const block = required(body, new RegExp(`switch ${key} \\{([\\s\\S]*?)\\n\\t\\}`), `switch ${key}`);
  return [...block.matchAll(/^\tcase (".*?"):/gm)].map(m => literals(m[1]));
};

function options(body) {
  const flags = new Set();
  // A TrimPrefix in the value decoder does not prove the parser accepts that spelling.
  const predicate = /(?:case |[!=]= |strings\.HasPrefix\((?:a|args\[i\]), |slices\.Contains\(args, )"(--?[a-z][\w-]*(?:=(?:true|false)?)?)"/g;
  for (const [, token] of body.matchAll(predicate)) flags.add(token);
  if (body.includes('strings.Cut(args[0], "=")')) {
    for (const match of body.matchAll(/flag == "(--[\w-]+)"/g)) flags.add(`${match[1]}=`);
  }
  return [...flags];
}

// Some commands hand their arguments to a helper. Each helper's shape is
// required, so one this reader can no longer follow fails instead of dropping flags.
function execOptions(body) {
  // Outer switch only: the value cases nest a second switch over the same names.
  const block = required(body, /\n\t\tswitch name \{\n([\s\S]*?)\n\t\t\}/, 'exec flag switch');
  const names = [...block.matchAll(/^\t\tcase (".*?"):/gm)].flatMap(m => literals(m[1]));
  const valueless = literals(required(body, /if inline && \((.*)\) \{/, 'exec valueless flags'));
  required(body, /name, value, inline := strings\.(Cut)\(args\[i\], "="\)/, 'exec inline values');
  // Only the switch accepts a flag; the parser also names flags it refuses a value for.
  return [...names, ...names.filter(n => !valueless.includes(n)).map(n => `${n}=`)];
}

// A name outside takeFilters' own list goes back to the handler, not into the filter.
function filterOptions(call, parser) {
  const known = literals(required(parser, /!slices\.Contains\(\[\]string\{(.*)\}, name\)/, 'filter names'));
  required(parser, /name, value, inline := strings\.(Cut)\(args\[i\], "="\)/, 'filter inline values');
  return literals(call).filter(n => known.includes(n)).flatMap(n => [n, `${n}=`]);
}

function skillOptions(body) {
  // ContinueOnError accepts one or two dashes and implements ErrHelp itself.
  const flags = ['-h', '--h', '-help', '--help'];
  for (const [, kind, key] of body.matchAll(/fs\.(\w+)\((?:&\w+, )?"([\w-]+)"/g)) {
    for (const prefix of ['-', '--']) {
      flags.push(prefix + key);
      if (kind !== 'Bool') flags.push(prefix + key + '=');
    }
  }
  return flags;
}

function goSettings(config) {
  const types = { string: 'string', int: 'integer', bool: 'boolean', '[]string': 'string[]',
    'map[string]string': 'string map', 'map[string]int': 'integer map' };
  const structs = new Map([...config.matchAll(/^type (\w+) struct \{\n([\s\S]*?)^\}/gm)].map(m => [m[1], m[2]]));
  const result = {};
  function visit(type, prefix) {
    const fields = structs.get(type);
    if (!fields) throw new Error(`Unknown TOML type ${type}`);
    for (const field of fields.split('\n').filter(line => line.includes('toml:'))) {
      const match = field.match(/^\s*\w+\s+(\S+)\s+`toml:"([^,"]+)/);
      if (!match) throw new Error(`Unrecognized TOML declaration: ${field}`);
      const [, value, tag] = match;
      const key = prefix + tag;
      if (Object.hasOwn(result, key)) throw new Error(`Duplicate TOML key ${key}`);
      result[key] = types[value] ?? 'table';
      if (!types[value]) {
        const nested = value.replace(/^map\[string\]/, '');
        visit(nested, key + (nested === value ? '.' : '.<name>.'));
      }
    }
  }
  visit('Config', '');
  return result;
}

export function extract({ cli, config, schemas, tag }) {
  const functions = new Map();
  for (const [, name, body] of cli.matchAll(/^func (?:\(r \*Runner\) )?(\w+)\([^\n]*\{\n([\s\S]*?)^\}/gm)) {
    functions.set(name, body);
  }
  function fn(name) {
    if (!functions.has(name)) throw new Error(`Missing Go parser: ${name}`);
    return functions.get(name);
  }
  const run = fn('Run');
  const global = fn('extractGlobalFlags');
  const commands = {};
  function add(name, aliases, body, flags = options(body)) {
    if (Object.hasOwn(commands, name)) throw new Error(`Duplicate dispatch: ${name}`);
    commands[name] = { aliases, flags, body };
  }
  const heads = [...run.matchAll(/^\tif sub == (.*) \{$/gm)].map(m => literals(m[1]));
  const globalAliases = literals(required(global, /else if sub == "" && \((.*)\) \{/, 'global command aliases'));
  for (const [name, ...aliases] of heads) {
    if (name === 'skill') {
      const body = fn('cmdSkill');
      const help = literals(required(body, /if len\(args\) == 0 (.*) \{/, 'skill help'));
      add('skill help', ['skill', ...help.filter(x => x !== 'help').map(x => `skill ${x}`)], body, []);
      for (const op of cases(body, 'op').flat()) add(`skill ${op}`, [], body, skillOptions(body));
    } else {
      add(name, aliases, '', []);
    }
  }
  const dispatch = required(run, /var cmdErr error\s+switch sub \{([\s\S]*?)\n\t\}/, 'Run dispatch');
  for (const [, names, handler] of dispatch.matchAll(/^\tcase (.*):\n\t\tcmdErr = r\.(\w+)\(/gm)) {
    const [name, ...aliases] = literals(names);
    const body = fn(handler);
    if (name === 'wt') {
      for (const [, group, sub] of body.matchAll(/^\tcase (.*):\n\t\treturn r\.(\w+)\(/gm)) {
        const [action, ...other] = literals(group).map(x => `wt ${x}`);
        add(action, other, fn(sub));
      }
    } else if (name === 'daemon') {
      const acts = literals(required(body, /case (args\[i\] == "[^"]+".*):/, 'daemon actions'));
      for (const act of acts) add(`daemon ${act}`, act === 'start' ? ['daemon'] : [], body, act === 'start' ? options(body) : []);
    } else if (name === 'db') {
      add(`db ${required(body, /args\[0\] != "(\w+)"/, 'db action')}`, [], body);
    } else if (name === 'hook' || name === 'bypass') {
      const parser = body + (body.includes('parseHookFlags(args)') ? fn('parseHookFlags') : '');
      for (const act of cases(body, name === 'hook' ? 'event' : 'action').flat()) add(`${name} ${act}`, [], parser);
    } else if (name === 'integrate' && body.includes('r.integrateHarnesses(')) {
      add(name, aliases, body + fn('integrateHarnesses'));
    } else if (body.includes('parseExec(args)')) {
      const parser = fn('parseExec');
      add(name, aliases, body + parser + fn('execCommandStarted'), execOptions(parser));
    } else if (body.includes('r.cmdGCDatabases(')) {
      add(name, aliases, body + fn('cmdGCDatabases'));
    } else if (body.includes('takeFilters(')) {
      const call = required(body, /takeFilters\("\w+", args, (.*)\)\n/, `${name} filters`);
      const parser = fn('takeFilters');
      add(name, aliases, body + parser, [...new Set([...options(body), ...filterOptions(call, parser)])]);
    } else {
      add(name, aliases, body);
    }
  }
  const defaults = {
    'trace --limit': required(fn('cmdTrace'), /limit := (\d+)/, 'trace limit'),
    'logs --tail': required(fn('cmdLogs'), /(?:if tail == 0 \{\s+tail = |tail := )([1-9]\d*)/, 'logs tail'),
    'up --timeout': required(fn('cmdUp'), /timeoutSec := (\d+)/, 'up timeout'),
    'gc --keep': required(fn('cmdGC'), /keep := (\d+)/, 'gc keep'),
    'daemon start --idle-timeout': required(fn('cmdDaemon'), /idleTimeout := (\d+) \* time.Minute/, 'daemon idle') + 'm',
    'idle_sleep': required(config, /c.IdleSleep = "([^"]+)"/, 'idle sleep'),
    version: required(config, /SchemaVersion\s+= (\d+)/, 'config version'),
    'proxy.port': required(config, /DefaultProxyPort\s+= (\d+)/, 'proxy port'),
    'env.default_policy': required(config, /c.Env.DefaultPolicy = "([^"]+)"/, 'policy'),
    'deps.strategy': required(config, /c.Deps.Strategy = "([^"]+)"/, 'strategy'),
    'database.mode': required(config, /c.Database.Mode = "([^"]+)"/, 'database mode'),
  };
  if (functions.has('parseExec')) {
    const kib = required(cli, /const defaultMaxOutputBytes = (\d+) << 10/, 'exec output limit');
    defaults['exec --max-output-bytes'] = String(kib * 1024);
  }
  return { tag, commands, schemas, settings: goSettings(config), defaults, globalAliases,
    flags: options(global).filter(x => !globalAliases.includes(x)), global, error: fn('emitError') };
}
