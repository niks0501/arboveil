import { execFileSync } from 'node:child_process';
import { existsSync, lstatSync, readFileSync, readdirSync } from 'node:fs';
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

function run(command, args, cwd = process.cwd()) {
  try {
    return execFileSync(command, args, {
      cwd, encoding: 'utf8', maxBuffer: 32 * 1024 * 1024,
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
  // A restored working copy can hide a staged edit from diff against HEAD.
  const diff = filter => {
    const args = ['--no-renames', '--name-only', '-z', `--diff-filter=${filter}`, base, '--'];
    return [...new Set([...paths('diff', ...args), ...paths('diff', '--cached', ...args)])];
  };
  const existing = diff('MDT');
  const changed = new Set([...existing, ...diff('A'), ...paths('ls-files', '--others', '--exclude-standard', '-z')]);
  if (process.env.ALLOW_TEST_EDITS !== '1') {
    const tests = existing.filter(path => testFile.test(path));
    if (tests.length) throw new Error(`Existing tests changed: ${tests.join(', ')}. Only with explicit permission set ALLOW_TEST_EDITS=1.`);
  }
  return changed;
}

function checkSizes(changed, base) {
  for (const path of new Set([...changed, ...limits.keys()])) {
    if (!source.test(path) || excluded.test(path) || sizeExempt.test(path)) continue;
    const size = lstatSync(path, { throwIfNoEntry: false })?.isFile() ? lines(read(path)) : 0;
    let limit = 1000;
    if (limits.has(path)) {
      if (size <= limit) throw new Error(`${path}: remove stale size allowance from scripts/check.mjs`);
      limit = Math.min(limits.get(path), lines(git('show', `${base}:${path}`)));
    }
    if (size > limit) throw new Error(`${path}: ${size} lines exceeds ${limit}`);
  }
}

// Exempt only the two existing storage operations, never an entire file.
const storage = new Map([
  ['site/src/Layout.astro', "document.documentElement.dataset.theme = localStorage.getItem('theme') || '';"],
  ['site/src/client.js', "localStorage.setItem('theme', html.dataset.theme);"],
]);
export function checkJS(path, text) {
  // Keep offsets for diagnostics, but do not mistake quoted examples for
  // directives or treat a comment as error handling.
  const tokens = /"(?:\\[\s\S]|[^"\\\r\n])*"|'(?:\\[\s\S]|[^'\\\r\n])*'|`(?:\\[\s\S]|[^`\\])*`|\/\/[^\n]*|\/\*[\s\S]*?\*\//g;
  const code = text.replace(tokens, token => {
    if (!token.startsWith('/')) return 'x'.repeat(token.length);
    const directive = /(@ts-ignore|@ts-nocheck|eslint-disable|oxlint-disable)\b/.exec(token);
    if (directive) throw new Error(`${path}: forbidden ${directive[1]}`);
    return ' '.repeat(token.length);
  });
  let exception = storage.get(path);
  for (const match of code.matchAll(/\bcatch\s*(?:\([^)]*\)\s*)?\{\s*\}/g)) {
    const before = text.slice(0, match.index).trimEnd();
    if (!exception || !before.endsWith('}') || !before.slice(0, -1).trimEnd().endsWith(exception)) {
      throw new Error(`${path}:${lines(before)}: empty catch block`);
    }
    exception = undefined;
  }
}

function lintJS(targets) {
  if (!targets.length) return '';
  if (!existsSync(oxlintBin)) {
    throw new Error(`Missing oxlint binary at ${oxlintBin}. Run npm ci --ignore-scripts from the repository root.`);
  }
  return run(process.execPath, [oxlintBin, '--deny-warnings', '-c', oxlintConfig, '--', ...targets]);
}

function verify({ hook, full }) {
  const base = process.env.ARBOVEIL_CHECK_BASE || 'HEAD';
  if (!['HEAD', 'HEAD^1'].includes(base) && !/^[a-f0-9]{40}$/.test(base)) {
    throw new Error('Expected HEAD, HEAD^1 or a full comparison SHA');
  }
  const changed = changes(base);
  if (hook && !changed.size) return;
  // Actions checks a synthetic merge or a push batch here. The draft job
  // validates the actual PR head or each first-parent integration instead.
  if (!hook && !(process.env.GITHUB_ACTIONS === 'true' && process.env.ARBOVEIL_CHECK_BASE)) {
    run(process.execPath, ['scripts/proposal.mjs']);
  }
  checkSizes(changed, base);
  const files = paths('ls-files', '-co', '--exclude-standard', '-z').filter(path => !excluded.test(path));
  const lintTargets = [];
  for (const path of files) {
    if (!jsSource.test(path) || !lstatSync(path, { throwIfNoEntry: false })?.isFile()) continue;
    checkJS(path, read(path));
    if (/\.[cm]?js$/.test(path)) run(process.execPath, ['--check', '--', path]);
    if (!hook || changed.has(path)) lintTargets.push(path);
  }
  lintJS(lintTargets);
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
  process.stdout.write(run(process.execPath, ['--test', 'scripts/check.test.mjs', 'scripts/lint.test.mjs', 'scripts/proposal.test.mjs']));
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
