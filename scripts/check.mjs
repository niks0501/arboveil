import { execFileSync } from 'node:child_process';
import { existsSync, lstatSync, mkdirSync, mkdtempDisposableSync, readFileSync, realpathSync, readdirSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';

const root = resolve(import.meta.dirname, '..');
const oxlintBin = resolve(root, 'node_modules/oxlint/bin/oxlint');
const oxlintConfig = resolve(root, '.oxlintrc.json');
const testFile = /(?:_test\.go|\.test\.(?:mjs|js|cjs|ts))$/i;
const jsSource = /\.(?:[cm]?js|[cm]?ts|[jt]sx|astro)$/;
const source = /\.(?:go|mjs|js|cjs|ts|mts|cts|tsx|jsx|astro|css|ps1|sh|rb)$/i;
const excluded = /^\.agents\/skills\/|(?:^|\/)testdata\//;
const sizeExempt = /^(?:site\/(?:pending|editions|history)|docs\/schemas)\//;
const limits = new Map([
  ['internal/db/db.go', 1331], ['internal/deps/deps.go', 1274],
  ['site/src/home.css', 1264], ['site/src/style.css', 1234],
]);
const lines = text => text ? text.split('\n').length - Number(text.endsWith('\n')) : 0;
const read = path => readFileSync(path, 'utf8');

function run(command, args, cwd = process.cwd(), encoding = 'utf8') {
  try {
    return execFileSync(command, args, {
      cwd, encoding, maxBuffer: 32 * 1024 * 1024,
      env: { ...process.env, CGO_ENABLED: '0' }, stdio: ['ignore', 'pipe', 'pipe'],
    });
  } catch (error) {
    throw new Error([`${command} ${args.join(' ')}`, error.stdout, error.stderr || error.message].filter(Boolean).join('\n'), { cause: error });
  }
}
const git = (...args) => run('git', args);
const paths = (...args) => git(...args).split('\0').filter(Boolean);

function changes(base) {
  // With rename detection off the old path is always a deletion, even when
  // the destination has a different extension or similarity is low.
  const diff = filter => paths('diff', '--no-renames', '--name-only', '-z', `--diff-filter=${filter}`, base, '--');
  const existing = new Set(diff('MDT'));
  const changed = new Set([...existing, ...diff('A'), ...paths('ls-files', '--others', '--exclude-standard', '-z')]);
  // Keep the mode and object ID from the same index snapshot as each path.
  // With -z and no renames, raw output alternates metadata and literal paths.
  const staged = new Map();
  const raw = paths('diff', '--cached', '--no-renames', '--raw', '--no-abbrev', '-z', base, '--');
  for (let i = 0; i < raw.length; i += 2) {
    const [, mode, , oid, status] = raw[i].split(' ');
    const path = raw[i + 1];
    changed.add(path);
    if (status !== 'A') existing.add(path);
    staged.set(path, mode.startsWith('100') ? oid : null);
  }
  if (process.env.ALLOW_TEST_EDITS !== '1') {
    const tests = [...existing].filter(path => testFile.test(path));
    if (tests.length) throw new Error(`Existing tests changed: ${tests.join(', ')}. Only with explicit permission set ALLOW_TEST_EDITS=1.`);
  }
  return { changed, staged };
}

function workingFile(path) {
  // A staged file may have been replaced by a link, including at a parent.
  for (let i = path.indexOf('/'); i !== -1; i = path.indexOf('/', i + 1)) {
    if (!lstatSync(path.slice(0, i), { throwIfNoEntry: false })?.isDirectory()) return;
  }
  if (lstatSync(path, { throwIfNoEntry: false })?.isFile()) return readFileSync(path);
}

function sources(files, changed, staged, base) {
  const scripts = [];
  for (const path of new Set([...changed, ...limits.keys(), ...files])) {
    const script = jsSource.test(path);
    const size = (changed.has(path) || limits.has(path)) && source.test(path) && !sizeExempt.test(path);
    if (excluded.test(path) || (!size && !script)) continue;
    const work = workingFile(path);
    const oid = staged.get(path);
    const blob = oid && run('git', ['cat-file', 'blob', oid], process.cwd(), 'buffer');
    const limit = limits.has(path) ? Math.min(limits.get(path), lines(git('show', `${base}:${path}`))) : 1000;
    function check(bytes, index) {
      const count = size && bytes ? lines(bytes.toString()) : 0;
      const name = index ? `Staged ${path}` : path;
      if (limits.has(path) && count <= 1000) throw new Error(`${name}: remove stale size allowance from scripts/check.mjs`);
      if (size && count > limit) throw new Error(`${name}: ${count} lines exceeds ${limit}`);
      if (script && bytes) scripts.push({ path, bytes, index });
    }
    check(work, false);
    if (staged.has(path) && !(blob && work?.equals(blob))) check(blob, true);
  }
  return scripts;
}

// Keep the edit guard and hook response contract available even before npm ci.
const require = createRequire(import.meta.url);
export function checkJS(path, text) {
  require('./script-policy.mjs').checkJS(path, text);
}

function checkScripts(scripts, changed, hook) {
  if (!scripts.length) return;
  if (!existsSync(oxlintBin)) {
    throw new Error(`Missing oxlint binary at ${oxlintBin}. Run npm ci --ignore-scripts from the repository root.`);
  }
  const sameRoot = realpathSync.native(process.cwd()) === realpathSync.native(root);
  const lint = (targets, cwd) => {
    if (!targets.length) return;
    if (cwd) writeFileSync(join(cwd, '.oxlintrc.json'), readFileSync(oxlintConfig));
    const config = cwd || sameRoot ? '.oxlintrc.json' : oxlintConfig;
    run(process.execPath, [oxlintBin, '--deny-warnings', '-c', config, '--', ...targets], cwd);
  };
  // Node and Oxlint need filenames. Mirror only differing blobs, preserving
  // relative paths for extension handling, lint overrides and diagnostics.
  const work = [], staged = [];
  let mirror;
  try {
    for (const { path, bytes, index } of scripts) {
      checkJS(path, bytes.toString());
      if (index) {
        mirror ??= mkdtempDisposableSync(join(tmpdir(), 'arboveil-index-'));
        const target = join(mirror.path, path);
        mkdirSync(dirname(target), { recursive: true });
        writeFileSync(target, bytes);
        staged.push(path);
      } else if (!hook || changed.has(path)) work.push(path);
      if (/\.[cm]?js$/.test(path)) run(process.execPath, ['--check', '--', path], index ? mirror.path : undefined);
    }
    lint(work);
    lint(staged, mirror?.path);
  } finally {
    mirror?.remove();
  }
}

function verify({ hook, full }) {
  const base = process.env.ARBOVEIL_CHECK_BASE || 'HEAD';
  if (!['HEAD', 'HEAD^1'].includes(base) && !/^[a-f0-9]{40}$/.test(base)) {
    throw new Error('Expected HEAD, HEAD^1 or a full comparison SHA');
  }
  const { changed, staged } = changes(base);
  if (hook && !changed.size) return;
  // Actions checks a synthetic merge or a push batch here. The draft job
  // validates the actual PR head or each first-parent integration instead.
  if (!hook && !(process.env.GITHUB_ACTIONS === 'true' && process.env.ARBOVEIL_CHECK_BASE)) {
    run(process.execPath, ['scripts/proposal.mjs']);
  }
  const files = paths('ls-files', '-co', '--exclude-standard', '-z').filter(path => !excluded.test(path));
  checkScripts(sources(files, changed, staged, base), changed, hook);
  run('go', ['vet', './...']);
  run('go', ['test', '-run=^$', './...']);
  const packages = new Set(['.']);
  if (hook) {
    const touched = new Set([...changed].filter(path => path.endsWith('.go')).map(dirname));
    for (const path of files) {
      const dir = dirname(path);
      if (dir !== '.' && path.endsWith('.go') && touched.has(dir) && existsSync(path)) {
        packages.add(`./${dir.replaceAll('\\', '/')}`);
      }
    }
  }
  const tests = full ? ['-p=1', '-count=1'] : ['-count=1', '-skip', 'E2E|WarmCommands|LoopbackOverhead'];
  const result = run('go', ['test', ...tests, ...(hook ? packages : ['./...'])]);
  if (hook) return;
  process.stdout.write(result);
  const verifierTests = readdirSync('scripts').filter(name => name.endsWith('.test.mjs')).map(name => join('scripts', name));
  process.stdout.write(run(process.execPath, ['--test', ...verifierTests]));
  // Only the launcher probe needs POSIX sh and a POSIX working directory.
  const platformArgs = process.platform === 'win32' ? ['--test-skip-pattern=^Impeccable CLI forwards literal targets'] : [];
  process.stdout.write(run(process.execPath, ['--test', ...platformArgs, '.agents/checks/impeccable.test.mjs']));
  if (full || (existsSync('site/node_modules') && [...changed].some(path => path.startsWith('site/')))) {
    if (!existsSync('site/node_modules')) throw new Error('Run npm ci --prefix site before --full');
    const tests = readdirSync('site', { withFileTypes: true }).filter(dir => dir.isDirectory() && dir.name !== 'node_modules')
      .flatMap(dir => readdirSync(join('site', dir.name)).filter(file => file.endsWith('.test.mjs')).map(file => join(dir.name, file)));
    process.stdout.write(run(process.execPath, ['--test', '--test-concurrency=1', ...tests], 'site'));
  }
}

function skip(event, tool) {
  if (event.hookEventName === 'Stop') return event.terminationReason !== 'NO_TOOL_CALL' || event.continuationActive;
  if (!['Bash', 'PowerShell', 'run_command'].includes(tool)) return false;
  const command = (event.tool_input?.command ?? event.toolCall?.args?.CommandLine ?? '').trim();
  return !/[;&|<>`$\r\n()]/.test(command) && /^(?:git (?:status|diff|log|show|ls-files)|pwd|ls|cat|Get-Content|Get-ChildItem|node scripts\/check\.mjs)(?:\s|$)/i.test(command)
    && !command.includes('--output');
}

export function main(args) {
  const hook = args[0] === '--hook' ? args[1] : undefined;
  let event = {}, tool, response = {};
  try {
    if (args.length && !(args.length === 1 && args[0] === '--full') &&
        !(args.length === 2 && ['claude', 'codex', 'antigravity'].includes(hook))) {
      throw new Error('Usage: node scripts/check.mjs [--full | --hook claude|codex|antigravity]');
    }
    if (hook) {
      event = JSON.parse(read(0));
      tool = event.toolCall?.name ?? event.tool_name;
      if (skip(event, tool)) return;
    }
    process.chdir(event.cwd ? run('git', ['rev-parse', '--show-toplevel'], event.cwd).trimEnd() : root);
    verify({ hook, full: args[0] === '--full' });
  } catch (error) {
    const reason = `Verification failed: ${error.message}`;
    if (hook !== 'antigravity') {
      console.error(reason);
      process.exitCode = 2;
    } else if (event?.hookEventName === 'Stop') response = { decision: 'continue', reason };
    else if (['write_file', 'edit_file'].includes(tool)) response = { overwriteResult: reason };
    else console.error(reason);
  } finally {
    if (hook === 'antigravity') console.log(JSON.stringify(response));
  }
}

if (import.meta.main) main(process.argv.slice(2));
