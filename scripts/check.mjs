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
const scriptWideTrigger = /(?:^|\/)(?:\.oxlintrc\.json|package(?:-lock)?\.json|tsconfig(?:\.[^/]+)?\.json|astro\.config\.[cm]?[jt]s)$|^scripts\/(?:check|script-policy|test-quality)\.mjs$/;
const maxFailureChars = 4000;
const maxWorkers = Math.max(1, Math.min(2, availableParallelism()));
const limits = new Map([
  ['internal/db/db.go', 1331], ['internal/deps/deps.go', 1274],
  ['site/src/home.css', 1264], ['site/src/style.css', 1234],
]);
const lines = text => text ? text.split('\n').length - Number(text.endsWith('\n')) : 0;
const read = path => readFileSync(path, 'utf8');
const byPath = (a, b) => a < b ? -1 : a > b ? 1 : 0;
const shellQuote = value => `'${value.replaceAll("'", "'\\''")}'`;
const quoteArg = value => /^[A-Za-z0-9._/:=,@+-]+$/.test(value) ? value : shellQuote(value);

function effectiveWorkers() {
  const configured = Number(process.env.GOMAXPROCS);
  const pMatch = (process.env.GOFLAGS || '').match(/(?:^|\s)-p(?:=|\s+)(\d+)\b/);
  const pLimit = pMatch ? Number(pMatch[1]) : Infinity;
  const envLimit = Number.isInteger(configured) && configured > 0 ? configured : maxWorkers;
  return Math.max(1, Math.min(maxWorkers, envLimit, Number.isInteger(pLimit) && pLimit > 0 ? pLimit : maxWorkers));
}

function workerEnv(workers = effectiveWorkers(), extra = {}) {
  const goflags = (process.env.GOFLAGS || '').replace(/(?:^|\s)-p(?:=|\s+)\S+/g, '').trim();
  const env = { ...process.env, CGO_ENABLED: '0', GOMAXPROCS: String(workers), ...extra };
  if (goflags) env.GOFLAGS = goflags;
  else delete env.GOFLAGS;
  return env;
}

function extractFailureLines(text) {
  const linesList = text.split(/\r?\n/);
  const primary = [];
  const secondary = [];
  for (let i = 0; i < linesList.length; i++) {
    const line = linesList[i];
    if (/(?:^--- FAIL:|^FAIL\t|^✖ |^  x |AssertionError|panic:|fatal:)/.test(line)) {
      primary.push(line);
      if (line.startsWith('--- FAIL:') && i + 1 < linesList.length && /^\s+/.test(linesList[i + 1])) {
        primary.push(linesList[i + 1]);
      }
    } else if (/(?:Error:|:\d+:)/.test(line)) {
      secondary.push(line);
    }
  }
  return (primary.length ? primary : secondary).slice(0, 12);
}

function safeRerun(command, args, full = false) {
  if (command === 'go') {
    const cmd = ['go', ...args.map(quoteArg)].join(' ');
    if (cmd.length <= 120) return cmd;
    return `go ${args[0]} ${quoteArg(args.at(-1))}`;
  }
  if (command === process.execPath && args.some(arg => arg.includes('oxlint'))) return 'npm run lint';
  return full ? 'node scripts/check.mjs --full' : 'node scripts/check.mjs';
}

function boundOutput(text, nextCommand = '') {
  const footer = nextCommand ? `\nNext: run ${nextCommand}` : '';
  if (text.length + footer.length <= maxFailureChars) return text + footer;
  const highlights = extractFailureLines(text).join('\n');
  const header = highlights ? `${highlights.slice(0, 1400)}\n...\n` : '';
  const remaining = maxFailureChars - header.length - footer.length;
  const notice = `\n... [${Math.max(0, text.length - remaining)} chars truncated] ...\n`;
  const keep = Math.max(200, remaining - notice.length);
  const head = Math.floor(keep * 0.55);
  return header + text.slice(0, head) + notice + text.slice(text.length - (keep - head)) + footer;
}

function boundCommand(command, args) {
  const full = `${command} ${args.join(' ')}`;
  return full.length <= 400 ? full : `${full.slice(0, 320)} ... (${args.length} args)`;
}

function run(command, args, cwd = process.cwd(), encoding = 'utf8', input, workers = effectiveWorkers(), full = false) {
  try {
    return execFileSync(command, args, {
      cwd, encoding, input, maxBuffer: 32 * 1024 * 1024,
      env: workerEnv(workers), stdio: [input === undefined ? 'ignore' : 'pipe', 'pipe', 'pipe'],
    });
  } catch (error) {
    const body = [error.stdout, error.stderr || error.message].filter(Boolean).join('\n');
    const details = boundOutput([boundCommand(command, args), body].filter(Boolean).join('\n'), safeRerun(command, args, full));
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
  const testEdits = [...existing].filter(path => testFile.test(path)).sort(byPath);
  if (enforceTestEdits && process.env.ALLOW_TEST_EDITS !== '1' && testEdits.length) {
    throw new Error(`Existing tests changed: ${testEdits.join(', ')}.\nNext: revert test edits, or set ALLOW_TEST_EDITS=1 only with explicit permission.`);
  }
  return { changed, staged, testEdits };
}

function isWorkingRegularFile(path) {
  for (let i = path.indexOf('/'); i !== -1; i = path.indexOf('/', i + 1)) {
    if (!lstatSync(path.slice(0, i), { throwIfNoEntry: false })?.isDirectory()) return false;
  }
  return Boolean(lstatSync(path, { throwIfNoEntry: false })?.isFile());
}

function workingFile(path) {
  if (isWorkingRegularFile(path)) return readFileSync(path);
}

function hasSnapshot(path, staged) {
  return isWorkingRegularFile(path) || Boolean(staged.get(path));
}

function buildTargets({ changed, staged, files, hook, widened, wideTriggers }) {
  const sortedRawChanged = [...changed].sort(byPath);
  const sortedChanged = sortedRawChanged.filter(path => !excluded.test(path));
  const cleanHook = Boolean(hook && !changed.size);
  const checkAllScripts = !hook || widened;
  const scriptPool = checkAllScripts ? new Set([...sortedChanged, ...files]) : new Set(sortedChanged);
  const gofmtTargets = [];
  const targets = [];
  const candidatePaths = cleanHook ? [] : [...new Set([...sortedChanged, ...limits.keys(), ...scriptPool])].sort(byPath);
  for (const path of candidatePaths) {
    if (excluded.test(path)) continue;
    const wantsSize = (changed.has(path) || limits.has(path)) && source.test(path) && !sizeExempt.test(path);
    const wantsScript = jsSource.test(path) && scriptPool.has(path);
    const wantsGofmt = hook && path.endsWith('.go') && changed.has(path);
    if (!wantsSize && !wantsScript && !wantsGofmt) continue;
    const available = hasSnapshot(path, staged);
    const checks = [];
    const targetReasons = [];
    if (wantsSize && (available || limits.has(path))) {
      checks.push('size');
      targetReasons.push(changed.has(path) ? 'changed source' : 'size allowance');
    }
    if (wantsScript && available) {
      checks.push('script-policy');
      if (/\.[cm]?js$/.test(path)) checks.push('node-check');
      checks.push('oxlint');
      targetReasons.push(changed.has(path) ? 'changed script' : widened ? `widened by ${wideTriggers.join(', ')}` : 'broad script check');
    }
    if (wantsGofmt && available) {
      checks.push('gofmt');
      targetReasons.push('changed Go source');
      gofmtTargets.push(path);
    }
    if (checks.length) targets.push({ path, checks, reasons: targetReasons });
  }
  return { targets, gofmtTargets, sortedRawChanged, sortedChanged, cleanHook, checkAllScripts };
}

function select({ base, hook, full, changed, staged, files, testEdits, workers }) {
  const sortedChanged = [...changed].filter(path => !excluded.test(path)).sort(byPath);
  const wideTriggers = sortedChanged.filter(path => scriptWideTrigger.test(path));
  const widened = Boolean(hook && wideTriggers.length);
  const hasGoChanges = Boolean(hook && sortedChanged.some(path => path.endsWith('.go')));
  const { targets, gofmtTargets, cleanHook, checkAllScripts } = buildTargets({ changed, staged, files, hook, widened, wideTriggers });
  const reasons = [];
  if (cleanHook) reasons.push('clean tree');
  if (widened) reasons.push(`widened script checks: ${wideTriggers.join(', ')}`);
  if (testEdits.length && process.env.ALLOW_TEST_EDITS !== '1') {
    reasons.push(`blocked existing test edits: ${testEdits.join(', ')}`);
  }
  return {
    mode: full ? 'full' : 'hook',
    base,
    workers,
    widened,
    fallback: false,
    cleanHook,
    checkAllScripts,
    testEdits,
    reasons,
    exclusions: ['.agents/skills/**', '**/testdata/**'],
    targets,
    go: {
      gofmt: gofmtTargets,
      staticGuards: hasGoChanges,
      vet: false,
      compile: false,
      packages: hasGoChanges ? ['.'] : [],
      reasons: [hasGoChanges ? 'changed Go source' : 'no Go changes'],
    },
    suites: {
      proposal: false,
      verifierTests: false,
      impeccableTest: false,
      siteTests: false,
    },
  };
}

function collectSources(selection, changed, staged, base) {
  const scripts = [];
  const goFiles = [];
  for (const target of selection.targets) {
    const { path, checks } = target;
    const script = checks.includes('script-policy');
    const go = checks.includes('gofmt');
    const size = checks.includes('size');
    const work = workingFile(path);
    const oid = staged.get(path);
    const blob = oid && run('git', ['cat-file', 'blob', oid], process.cwd(), 'buffer');
    const limit = limits.has(path) ? Math.min(limits.get(path), lines(git('show', `${base}:${path}`))) : 1000;
    function check(bytes, index) {
      const count = size && bytes ? lines(bytes.toString()) : 0;
      const name = index ? `Staged ${path}` : path;
      if (limits.has(path) && count <= 1000) {
        throw new Error(`${name}: remove stale size allowance from scripts/check.mjs\nNext: delete the ${path} entry from limits in scripts/check.mjs`);
      }
      if (size && count > limit) {
        throw new Error(`${name}: ${count} lines exceeds ${limit}\nNext: reduce ${path} to ${limit} lines or fewer`);
      }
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

function checkScripts(scripts, workers) {
  if (!scripts.length) return;
  if (!existsSync(oxlintBin)) {
    throw new Error(`Missing oxlint binary at ${oxlintBin}. Run npm ci --ignore-scripts from the repository root.`);
  }
  const sameRoot = realpathSync.native(process.cwd()) === realpathSync.native(root);
  const lint = (targets, cwd) => {
    if (!targets.length) return;
    if (cwd) writeFileSync(join(cwd, '.oxlintrc.json'), readFileSync(oxlintConfig));
    const config = cwd || sameRoot ? '.oxlintrc.json' : oxlintConfig;
    run(process.execPath, [oxlintBin, '--deny-warnings', `--threads=${workers}`, '-c', config, '--', ...targets], cwd, 'utf8', undefined, workers);
  };
  // Node and Oxlint need filenames. Mirror only differing blobs, preserving
  // relative paths for extension handling, lint overrides and diagnostics.
  const work = [], staged = [];
  let mirror;
  try {
    for (const { path, bytes, index } of scripts) {
      try {
        checkJS(path, bytes.toString());
      } catch (error) {
        throw new Error(`${error.message}\nNext: fix the script policy violation in ${path}`, { cause: error });
      }
      if (index) {
        mirror ??= mkdtempDisposableSync(join(tmpdir(), 'arboveil-index-'));
        const target = join(mirror.path, path);
        mkdirSync(dirname(target), { recursive: true });
        writeFileSync(target, bytes);
        staged.push(path);
      } else work.push(path);
      if (/\.[cm]?js$/.test(path)) run(process.execPath, ['--check', '--', path], index ? mirror.path : undefined, 'utf8', undefined, workers);
    }
    lint(work);
    lint(staged, mirror?.path);
  } finally {
    mirror?.remove();
  }
}

function resolveGofmt(workers) {
  let goroot;
  try {
    goroot = run('go', ['env', 'GOROOT'], process.cwd(), 'utf8', undefined, workers).trim();
  } catch (error) {
    throw new Error(`Could not resolve gofmt from selected Go toolchain.\n${error.message}\nNext: install Go matching go.mod`, { cause: error });
  }
  const candidate = join(goroot, 'bin', process.platform === 'win32' ? 'gofmt.exe' : 'gofmt');
  if (!goroot || !existsSync(candidate)) {
    throw new Error(`Selected Go toolchain at ${goroot || '(empty GOROOT)'} is missing ${candidate}\nNext: install Go matching go.mod so gofmt is available`);
  }
  return candidate;
}

function checkGofmt(goFiles, gofmtBin, workers) {
  for (const { path, bytes, index } of goFiles) {
    const label = index ? `Staged ${path}` : path;
    let formatted;
    try {
      formatted = execFileSync(gofmtBin, [], {
        input: bytes, maxBuffer: 32 * 1024 * 1024,
        env: workerEnv(workers), stdio: ['pipe', 'pipe', 'pipe'],
      });
    } catch (error) {
      const detail = boundOutput((error.stderr?.toString() || error.message).trim());
      const next = error.code === 'ENOENT' ? 'install Go matching go.mod so gofmt is available' : `fix Go syntax in ${shellQuote(path)}`;
      throw new Error(`${label}: gofmt failed\n${detail}\nNext: ${next}`, { cause: error });
    }
    // Compare with LF line endings so Windows CRLF checkouts are not flagged as gofmt drift.
    const normalized = Buffer.from(bytes.toString('utf8').replaceAll('\r\n', '\n'));
    if (!normalized.equals(formatted)) {
      const quoted = shellQuote(path);
      const next = index
        ? `inspect staged bytes with git show ${shellQuote(`:${path}`)}, format and re-stage`
        : `${shellQuote(gofmtBin)} -w -- ${quoted}`;
      throw new Error(`${label}: gofmt formatting mismatch\nNext: run ${next}`);
    }
  }
}

function runGuardTests(cwd, workers, label, testNames, target = '.') {
  let stdout = '';
  let exitError;
  const pattern = testNames.length === 1 ? `^${testNames[0]}$` : `^(${testNames.join('|')})$`;
  try {
    stdout = execFileSync('go', ['test', '-json', `-p=${workers}`, '-count=1', '-run', pattern, target], {
      cwd, encoding: 'utf8', maxBuffer: 32 * 1024 * 1024,
      env: workerEnv(workers), stdio: ['ignore', 'pipe', 'pipe'],
    });
  } catch (error) {
    exitError = error;
    stdout = error.stdout?.toString() || '';
  }
  const passed = new Set();
  const skipped = new Set();
  const outputLines = [];
  for (const line of stdout.split(/\r?\n/)) {
    if (!line.trim()) continue;
    try {
      const event = JSON.parse(line);
      if (event.Output) outputLines.push(event.Output.trimEnd());
      if (testNames.includes(event.Test)) {
        if (event.Action === 'pass') passed.add(event.Test);
        if (event.Action === 'skip') skipped.add(event.Test);
      }
    } catch {
      outputLines.push(line);
    }
  }
  const missing = testNames.filter(name => !passed.has(name));
  if (exitError || missing.length || skipped.size) {
    const failedName = [...skipped][0] ?? missing[0] ?? testNames[0];
    const reason = exitError
      ? boundOutput(outputLines.join('\n') || exitError.stderr?.toString() || exitError.message)
      : skipped.size
        ? `${[...skipped].join(', ')} was skipped`
        : `${missing.join(', ')} did not report a pass (empty or filtered selection)`;
    throw new Error(`${label}: ${failedName} failed\n${reason}\nNext: fix the violation or remove skip filters and run go test -run '${pattern}' .`, exitError ? { cause: exitError } : undefined);
  }
}

function checkStaticGuards(staged, workers) {
  const hasQualityGuard = existsSync('test_quality_guards_test.go');
  const guardNames = hasQualityGuard ? ['TestStaticGuards', 'TestTestQualityGuards'] : ['TestStaticGuards'];
  runGuardTests(process.cwd(), workers, 'Working tree', guardNames);
  const stagedGoPaths = [...staged.keys()].filter(path => !excluded.test(path) && path.endsWith('.go'));
  if (!stagedGoPaths.length) return;
  const mirror = mkdtempDisposableSync(join(tmpdir(), 'arboveil-go-index-'));
  try {
    const write = (rel, bytes) => {
      const target = join(mirror.path, rel);
      mkdirSync(dirname(target), { recursive: true });
      writeFileSync(target, bytes);
    };
    const readIndex = path => run('git', ['show', `:${path}`], process.cwd(), 'buffer');
    // Pass only the guard test file(s) as compiled files so staged Go sources
    // stay at their real paths as data without executing staged init() or TestMain.
    const indexGo = new Set([
      ...paths('ls-files', '--cached', '-z', '--', 'internal/supervisor/*.go'),
      ...stagedGoPaths.filter(path => staged.get(path)),
    ]);
    for (const path of indexGo) {
      if (excluded.test(path)) continue;
      if (path === 'static_guards_test.go' || (hasQualityGuard && path === 'test_quality_guards_test.go')) {
        let alias = path.replace('_test.go', '_staged_test.go');
        while (indexGo.has(alias)) alias = `_${alias}`;
        write(alias, readIndex(path));
      } else {
        write(path, readIndex(path));
      }
    }
    write('go.mod', staged.has('go.mod') && staged.get('go.mod') ? readIndex('go.mod') : readFileSync('go.mod'));
    write('static_guards_test.go', readFileSync('static_guards_test.go'));
    if (hasQualityGuard) write('test_quality_guards_test.go', readFileSync('test_quality_guards_test.go'));
    const guardFiles = hasQualityGuard ? ['static_guards_test.go', 'test_quality_guards_test.go'] : ['static_guards_test.go'];
    for (let i = 0; i < guardFiles.length; i++) {
      runGuardTests(mirror.path, workers, 'Staged snapshot', [guardNames[i]], guardFiles[i]);
    }
  } finally {
    mirror.remove();
  }
}

async function verify({ hook, full, broad, planJson }) {
  const base = process.env.ARBOVEIL_CHECK_BASE || 'HEAD';
  if (!['HEAD', 'HEAD^1'].includes(base) && !/^[a-f0-9]{40}$/.test(base)) {
    throw new Error('Expected HEAD, HEAD^1 or a full comparison SHA');
  }
  const workers = effectiveWorkers();
  const { changed, staged, testEdits } = changes(base, { enforceTestEdits: !planJson });
  const wideTriggers = [...changed].some(path => !excluded.test(path) && scriptWideTrigger.test(path));
  const checkAllScripts = !hook || wideTriggers;
  const files = checkAllScripts && !(hook && !changed.size)
    ? paths('ls-files', '-co', '--exclude-standard', '-z').filter(path => !excluded.test(path))
    : [];
  let selection;
  if (hook) {
    selection = select({ base, hook, full, changed, staged, files, testEdits, workers });
  } else {
    const { collectFinishSelection, loadGoGraph, selectFinishPlan } = await import('./select-checks.mjs');
    const finishInfo = collectFinishSelection({
      git,
      readBlob: oid => run('git', ['cat-file', 'blob', oid], process.cwd(), 'buffer'),
      env: process.env,
      changed,
      staged,
      isWorkingRegularFile,
      readFile: workingFile,
    });
    const needsGraph = !full && !broad && process.env.GITHUB_ACTIONS !== 'true' && finishInfo.selectionAvailable &&
      finishInfo.selectionPaths.some(p => p.endsWith('.go') || p.startsWith('docs/schemas/') || p === 'site/package-lock.json' ||
        p.startsWith('docs/packaging/') || p.startsWith('npm/') || p === 'internal/onboarding/SKILL.md' ||
        p === 'internal/proxy/fleet.html' || p.startsWith('cmd/arboveil/') || p === 'README.md' ||
        (p.startsWith('internal/') && p.includes('/testdata/')));
    const goGraph = needsGraph ? loadGoGraph({ run, cwd: process.cwd(), workers }) : null;
    selection = selectFinishPlan({
      base,
      full,
      broadFlag: broad,
      env: process.env,
      workers,
      changed,
      staged,
      files,
      testEdits,
      ...finishInfo,
      goGraph,
      siteModulesInstalled: existsSync('site/node_modules'),
      buildTargets: opts => buildTargets(opts).targets,
    });
  }
  if (planJson) {
    const { cleanHook: _c, checkAllScripts: _a, ...publicPlan } = selection;
    console.log(JSON.stringify(publicPlan, null, 2));
    return;
  }
  if (selection.cleanHook) return;
  if (selection.suites.proposal) run(process.execPath, ['scripts/proposal.mjs']);
  const { scripts, goFiles } = collectSources(selection, changed, staged, base);
  checkScripts(scripts, workers);
  if (hook) {
    if (selection.go.staticGuards) {
      const gofmtBin = goFiles.length ? resolveGofmt(workers) : null;
      if (goFiles.length) checkGofmt(goFiles, gofmtBin, workers);
      checkStaticGuards(staged, workers);
    }
    return;
  }
  if (selection.go.packages.length) {
    run('go', ['vet', ...selection.go.packages], process.cwd(), 'utf8', undefined, workers, full);
    if (selection.fallback) {
      run('go', ['test', `-p=${workers}`, '-run=^$', ...selection.go.packages], process.cwd(), 'utf8', undefined, workers, full);
    }
    const goArgs = full
      ? ['-p=1', '-count=1', ...selection.go.packages]
      : [`-p=${workers}`, '-count=1', ...(selection.go.skip ? ['-skip', selection.go.skip] : []), ...selection.go.packages];
    process.stdout.write(run('go', ['test', ...goArgs], process.cwd(), 'utf8', undefined, full ? 1 : workers, full));
  }
  if (selection.suites.verifierTests) {
    const verifierTests = readdirSync('scripts').filter(name => name.endsWith('.test.mjs')).map(name => join('scripts', name));
    process.stdout.write(run(process.execPath, ['--test', `--test-concurrency=${workers}`, ...verifierTests], process.cwd(), 'utf8', undefined, workers, full));
  }
  if (selection.suites.impeccableTest) {
    // Only the launcher probe needs POSIX sh and a POSIX working directory.
    const platformArgs = process.platform === 'win32' ? ['--test-skip-pattern=^Impeccable CLI forwards literal targets'] : [];
    process.stdout.write(run(process.execPath, ['--test', `--test-concurrency=${workers}`, ...platformArgs, '.agents/checks/impeccable.test.mjs'], process.cwd(), 'utf8', undefined, workers, full));
  }
  if (selection.suites.siteTests) {
    if (!existsSync('site/node_modules')) throw new Error('Run npm ci --prefix site before --full');
    const tests = readdirSync('site', { withFileTypes: true }).filter(dir => dir.isDirectory() && dir.name !== 'node_modules')
      .flatMap(dir => readdirSync(join('site', dir.name)).filter(file => file.endsWith('.test.mjs')).map(file => join(dir.name, file)));
    process.stdout.write(run(process.execPath, ['--test', '--test-concurrency=1', ...tests], 'site', 'utf8', undefined, 1, full));
  }
}

function skip(event, tool) {
  if (event.hookEventName === 'Stop') return event.terminationReason !== 'NO_TOOL_CALL' || event.continuationActive;
  if (!['Bash', 'PowerShell', 'run_command'].includes(tool)) return false;
  const command = (event.tool_input?.command ?? event.toolCall?.args?.CommandLine ?? '').trim();
  return !/[;&|<>`$\r\n()]/.test(command) && /^(?:git (?:status|diff|log|show|ls-files)|pwd|ls|cat|Get-Content|Get-ChildItem|node scripts\/check\.mjs)(?:\s|$)/i.test(command)
    && !command.includes('--output');
}

export async function main(args) {
  const planJson = args.includes('--plan=json');
  const broad = args.includes('--broad');
  const rest = args.filter(arg => arg !== '--plan=json' && arg !== '--broad');
  const hook = rest[0] === '--hook' ? rest[1] : undefined;
  let event = {}, tool, response = {};
  try {
    if (rest.length && !(rest.length === 1 && rest[0] === '--full') &&
        !(rest.length === 2 && ['claude', 'codex', 'antigravity'].includes(hook))) {
      throw new Error('Usage: node scripts/check.mjs [--full | --broad | --hook claude|codex|antigravity] [--plan=json]');
    }
    if (hook && !planJson) {
      event = JSON.parse(read(0));
      tool = event.toolCall?.name ?? event.tool_name;
      if (skip(event, tool)) return;
    }
    const targetDir = event.cwd ? run('git', ['rev-parse', '--show-toplevel'], event.cwd).trimEnd()
      : planJson ? run('git', ['rev-parse', '--show-toplevel'], process.cwd()).trimEnd()
      : root;
    process.chdir(targetDir);
    await verify({ hook, full: rest[0] === '--full', broad, planJson });
  } catch (error) {
    const reason = `Verification failed: ${error.message}`;
    const bounded = reason.length > maxFailureChars + 64 ? boundOutput(reason) : reason;
    if (hook !== 'antigravity' || planJson) {
      console.error(bounded);
      process.exitCode = 2;
    } else if (event?.hookEventName === 'Stop') response = { decision: 'continue', reason: bounded };
    else if (['write_file', 'edit_file'].includes(tool)) response = { overwriteResult: bounded };
    else console.error(bounded);
  } finally {
    if (hook === 'antigravity' && !planJson) console.log(JSON.stringify(response));
  }
}

if (import.meta.main) main(process.argv.slice(2));
