import { execFileSync } from 'node:child_process';
import { existsSync, lstatSync, mkdirSync, mkdtempDisposableSync, readFileSync, realpathSync, readdirSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { availableParallelism, tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';

const root = resolve(import.meta.dirname, '..');
const oxlintBin = resolve(root, 'node_modules/oxlint/bin/oxlint');
const oxlintConfig = resolve(root, '.oxlintrc.json');
const testFile = /(?:_test\.go|\.test\.(?:mjs|js|cjs|ts))$/i;
const jsSource = /\.(?:[cm]?js|[cm]?ts|[jt]sx|astro)$/;
const source = /\.(?:go|mjs|js|cjs|ts|mts|cts|tsx|jsx|astro|css|ps1|sh|rb)$/i;
const excluded = /^\.agents\/skills\/|(?:^|\/)testdata\//;
const sizeExempt = /^(?:site\/(?:pending|editions|history)|docs\/schemas)\//;
const scriptWideTrigger = /^(?:\.oxlintrc\.json|package(?:-lock)?\.json|scripts\/(?:check|script-policy)\.mjs)$/;
const maxFailureChars = 4000;
const maxWorkers = Math.max(1, Math.min(2, availableParallelism()));
const limits = new Map([
  ['internal/db/db.go', 1331], ['internal/deps/deps.go', 1274],
  ['site/src/home.css', 1264], ['site/src/style.css', 1234],
]);
const lines = text => text ? text.split('\n').length - Number(text.endsWith('\n')) : 0;
const read = path => readFileSync(path, 'utf8');
const byPath = (a, b) => a < b ? -1 : a > b ? 1 : 0;

function boundOutput(text) {
  if (text.length <= maxFailureChars) return text;
  const notice = `\n... [${text.length - maxFailureChars} chars truncated] ...\n`;
  const keep = maxFailureChars - notice.length;
  const head = Math.floor(keep * 0.65);
  return text.slice(0, head) + notice + text.slice(text.length - (keep - head));
}

function workerEnv(extra = {}) {
  const configured = Number(process.env.GOMAXPROCS);
  const gomaxprocs = Number.isInteger(configured) && configured > 0 ? Math.min(configured, maxWorkers) : maxWorkers;
  return { ...process.env, CGO_ENABLED: '0', GOMAXPROCS: String(gomaxprocs), ...extra };
}

function boundCommand(command, args) {
  const full = `${command} ${args.join(' ')}`;
  return full.length <= 400 ? full : `${full.slice(0, 320)} ... (${args.length} args)`;
}

function run(command, args, cwd = process.cwd(), encoding = 'utf8', input) {
  try {
    return execFileSync(command, args, {
      cwd, encoding, input, maxBuffer: 32 * 1024 * 1024,
      env: workerEnv(), stdio: [input === undefined ? 'ignore' : 'pipe', 'pipe', 'pipe'],
    });
  } catch (error) {
    const details = boundOutput([boundCommand(command, args), error.stdout, error.stderr || error.message].filter(Boolean).join('\n'));
    throw new Error(details, { cause: error });
  }
}
const git = (...args) => run('git', args);
const paths = (...args) => git(...args).split('\0').filter(Boolean);

function changes(base, { enforceTestEdits = true } = {}) {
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
  const testEdits = [...existing].filter(path => testFile.test(path));
  if (enforceTestEdits && process.env.ALLOW_TEST_EDITS !== '1' && testEdits.length) {
    throw new Error(`Existing tests changed: ${testEdits.join(', ')}. Only with explicit permission set ALLOW_TEST_EDITS=1.`);
  }
  return { changed, staged, testEdits };
}

function workingFile(path) {
  // A staged file may have been replaced by a link, including at a parent.
  for (let i = path.indexOf('/'); i !== -1; i = path.indexOf('/', i + 1)) {
    if (!lstatSync(path.slice(0, i), { throwIfNoEntry: false })?.isDirectory()) return;
  }
  if (lstatSync(path, { throwIfNoEntry: false })?.isFile()) return readFileSync(path);
}

function sources(files, changed, staged, base, { checkAllScripts, checkGo }) {
  const scripts = [];
  const goFiles = [];
  const candidates = new Set([...changed, ...limits.keys(), ...(checkAllScripts ? files : [])]);
  for (const path of candidates) {
    const script = jsSource.test(path) && (checkAllScripts || changed.has(path));
    const go = checkGo && path.endsWith('.go') && changed.has(path);
    const size = (changed.has(path) || limits.has(path)) && source.test(path) && !sizeExempt.test(path);
    if (excluded.test(path) || (!size && !script && !go)) continue;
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
      if (go && bytes) goFiles.push({ path, bytes, index });
    }
    check(work, false);
    if (staged.has(path) && !(blob && work?.equals(blob))) check(blob, true);
  }
  return { scripts, goFiles };
}

// Keep the edit guard and hook response contract available even before npm ci.
const require = createRequire(import.meta.url);
export function checkJS(path, text) {
  require('./script-policy.mjs').checkJS(path, text);
}

function checkScripts(scripts) {
  if (!scripts.length) return;
  if (!existsSync(oxlintBin)) {
    throw new Error(`Missing oxlint binary at ${oxlintBin}. Run npm ci --ignore-scripts from the repository root.`);
  }
  const sameRoot = realpathSync.native(process.cwd()) === realpathSync.native(root);
  const lint = (targets, cwd) => {
    if (!targets.length) return;
    if (cwd) writeFileSync(join(cwd, '.oxlintrc.json'), readFileSync(oxlintConfig));
    const config = cwd || sameRoot ? '.oxlintrc.json' : oxlintConfig;
    run(process.execPath, [oxlintBin, '--deny-warnings', `--threads=${maxWorkers}`, '-c', config, '--', ...targets], cwd);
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
      } else work.push(path);
      if (/\.[cm]?js$/.test(path)) run(process.execPath, ['--check', '--', path], index ? mirror.path : undefined);
    }
    lint(work);
    lint(staged, mirror?.path);
  } finally {
    mirror?.remove();
  }
}

function checkGofmt(goFiles) {
  for (const { path, bytes, index } of goFiles) {
    const label = index ? `Staged ${path}` : path;
    let formatted;
    try {
      formatted = execFileSync('gofmt', [], {
        input: bytes, maxBuffer: 32 * 1024 * 1024,
        env: workerEnv(), stdio: ['pipe', 'pipe', 'pipe'],
      });
    } catch (error) {
      const detail = boundOutput((error.stderr?.toString() || error.message).trim());
      const next = error.code === 'ENOENT' ? 'install Go matching go.mod so gofmt is on PATH' : `fix Go syntax in ${path}`;
      throw new Error(`${label}: gofmt failed\n${detail}\nNext: ${next}`, { cause: error });
    }
    if (!bytes.equals(formatted)) {
      const next = index ? `gofmt -w ${path} and re-stage` : `gofmt -w ${path}`;
      throw new Error(`${label}: gofmt formatting mismatch\nNext: run ${next}`);
    }
  }
}

function buildPlan({ base, hook, full, changed, files }) {
  const mode = hook ? 'hook' : full ? 'full' : 'finish';
  const sortedChanged = [...changed].filter(path => !excluded.test(path)).sort(byPath);
  const wideTriggers = sortedChanged.filter(path => scriptWideTrigger.test(path));
  const widened = Boolean(hook && wideTriggers.length);
  const checkAllScripts = !hook || widened;
  const changedGo = sortedChanged.filter(path => path.endsWith('.go'));
  const reasons = [];
  if (hook && !changed.size) reasons.push('clean tree');
  if (widened) reasons.push(`widened script checks: ${wideTriggers.join(', ')}`);
  if (!hook) reasons.push(full ? 'full local check' : 'broad finish check');
  const scriptPool = checkAllScripts ? new Set([...sortedChanged, ...files]) : new Set(sortedChanged);
  const targets = [];
  for (const path of [...new Set([...sortedChanged, ...limits.keys(), ...scriptPool])].sort(byPath)) {
    if (excluded.test(path)) continue;
    const checks = [];
    const targetReasons = [];
    if ((changed.has(path) || limits.has(path)) && source.test(path) && !sizeExempt.test(path)) {
      checks.push('size');
      targetReasons.push(changed.has(path) ? 'changed source' : 'size allowance');
    }
    if (jsSource.test(path) && scriptPool.has(path)) {
      checks.push('script-policy');
      if (/\.[cm]?js$/.test(path)) checks.push('node-check');
      checks.push('oxlint');
      targetReasons.push(changed.has(path) ? 'changed script' : widened ? `widened by ${wideTriggers.join(', ')}` : 'broad script check');
    }
    if (hook && path.endsWith('.go') && changed.has(path)) {
      checks.push('gofmt');
      targetReasons.push('changed Go source');
    }
    if (checks.length) targets.push({ path, checks, reasons: targetReasons });
  }
  const goReasons = [];
  if (hook) {
    if (changedGo.length) goReasons.push('changed Go source');
    else goReasons.push('no Go changes');
  } else {
    goReasons.push(full ? 'full local check' : 'broad finish check');
  }
  return {
    mode,
    base,
    workers: maxWorkers,
    widened,
    fallback: !hook,
    reasons,
    exclusions: ['.agents/skills/**', '**/testdata/**'],
    targets,
    go: {
      gofmt: hook ? changedGo : [],
      staticGuards: hook ? changedGo.length > 0 : false,
      vet: !hook,
      compile: !hook,
      packages: hook ? (changedGo.length ? ['.'] : []) : ['./...'],
      reasons: goReasons,
    },
    suites: {
      proposal: !hook && !(process.env.GITHUB_ACTIONS === 'true' && process.env.ARBOVEIL_CHECK_BASE),
      verifierTests: !hook,
      impeccableTest: !hook,
      siteTests: !hook && (full || (existsSync('site/node_modules') && sortedChanged.some(path => path.startsWith('site/')))),
    },
  };
}

function verify({ hook, full, planJson }) {
  const base = process.env.ARBOVEIL_CHECK_BASE || 'HEAD';
  if (!['HEAD', 'HEAD^1'].includes(base) && !/^[a-f0-9]{40}$/.test(base)) {
    throw new Error('Expected HEAD, HEAD^1 or a full comparison SHA');
  }
  const { changed, staged } = changes(base, { enforceTestEdits: !planJson });
  if (hook && !changed.size) {
    if (planJson) console.log(JSON.stringify(buildPlan({ base, hook, full, changed, files: [] }), null, 2));
    return;
  }
  const wideTriggers = [...changed].some(path => !excluded.test(path) && scriptWideTrigger.test(path));
  const checkAllScripts = !hook || wideTriggers;
  const files = checkAllScripts || planJson
    ? paths('ls-files', '-co', '--exclude-standard', '-z').filter(path => !excluded.test(path))
    : [];
  if (planJson) {
    console.log(JSON.stringify(buildPlan({ base, hook, full, changed, files }), null, 2));
    return;
  }
  // Actions checks a synthetic merge or a push batch here. The draft job
  // validates the actual PR head or each first-parent integration instead.
  if (!hook && !(process.env.GITHUB_ACTIONS === 'true' && process.env.ARBOVEIL_CHECK_BASE)) {
    run(process.execPath, ['scripts/proposal.mjs']);
  }
  const hasGoChanges = [...changed].some(path => !excluded.test(path) && path.endsWith('.go'));
  const { scripts, goFiles } = sources(files, changed, staged, base, { checkAllScripts, checkGo: Boolean(hook && hasGoChanges) });
  checkScripts(scripts);
  if (hook) {
    if (hasGoChanges) {
      checkGofmt(goFiles);
      run('go', ['test', `-p=${maxWorkers}`, '-count=1', '-run', '^TestStaticGuards$', '.']);
    }
    return;
  }
  run('go', ['vet', './...']);
  run('go', ['test', `-p=${maxWorkers}`, '-run=^$', './...']);
  const tests = full ? ['-p=1', '-count=1'] : [`-p=${maxWorkers}`, '-count=1', '-skip', 'E2E|WarmCommands|LoopbackOverhead'];
  process.stdout.write(run('go', ['test', ...tests, './...']));
  const verifierTests = readdirSync('scripts').filter(name => name.endsWith('.test.mjs')).map(name => join('scripts', name));
  process.stdout.write(run(process.execPath, ['--test', `--test-concurrency=${maxWorkers}`, ...verifierTests]));
  // Only the launcher probe needs POSIX sh and a POSIX working directory.
  const platformArgs = process.platform === 'win32' ? ['--test-skip-pattern=^Impeccable CLI forwards literal targets'] : [];
  process.stdout.write(run(process.execPath, ['--test', `--test-concurrency=${maxWorkers}`, ...platformArgs, '.agents/checks/impeccable.test.mjs']));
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
  const planJson = args.includes('--plan=json');
  const rest = args.filter(arg => arg !== '--plan=json');
  const hook = rest[0] === '--hook' ? rest[1] : undefined;
  let event = {}, tool, response = {};
  try {
    if (rest.length && !(rest.length === 1 && rest[0] === '--full') &&
        !(rest.length === 2 && ['claude', 'codex', 'antigravity'].includes(hook))) {
      throw new Error('Usage: node scripts/check.mjs [--full | --hook claude|codex|antigravity] [--plan=json]');
    }
    if (hook) {
      event = JSON.parse(read(0));
      tool = event.toolCall?.name ?? event.tool_name;
      if (skip(event, tool)) return;
    }
    process.chdir(event.cwd ? run('git', ['rev-parse', '--show-toplevel'], event.cwd).trimEnd() : root);
    verify({ hook, full: rest[0] === '--full', planJson });
  } catch (error) {
    const reason = boundOutput(`Verification failed: ${error.message}`);
    if (hook !== 'antigravity' || planJson) {
      console.error(reason);
      process.exitCode = 2;
    } else if (event?.hookEventName === 'Stop') response = { decision: 'continue', reason };
    else if (['write_file', 'edit_file'].includes(tool)) response = { overwriteResult: reason };
    else console.error(reason);
  } finally {
    if (hook === 'antigravity' && !planJson) console.log(JSON.stringify(response));
  }
}

if (import.meta.main) main(process.argv.slice(2));
