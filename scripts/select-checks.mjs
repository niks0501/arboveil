import { dirname } from 'node:path';

export const modulePath = 'github.com/niks0501/arboveil';
export const defaultSkipPattern = 'E2E|WarmCommands|LoopbackOverhead';

const byPath = (a, b) => a < b ? -1 : a > b ? 1 : 0;
const pendingNotePattern = /^site\/pending\/[^/]+\.json$/;
const broadTriggerPattern = /^(?:go\.(?:mod|sum|work|work\.sum)|package(?:-lock)?\.json|\.oxlintrc\.json|\.gitignore|\.github\/|AGENTS\.md$|CLAUDE\.md$|scripts\/(?:check|select-checks|script-policy|test-quality|proposal)\.mjs$)/;
const verifierInputPattern = /^(?:scripts\/|\.agents\/hooks\.json$|\.claude\/|\.codex\/|\.gemini\/|site\/history\/pending\.mjs$|site\/automation\/(?:content|github)\.mjs$|site\/automation\/review\.json$)/;
const impeccableInputPattern = /^\.agents\/(?:checks|skills\/impeccable)\//;
const siteSharedInputPattern = /^(?:site\/|DESIGN\.md$|\.agents\/skills\/|docs\/(?:integrations|schemas|packaging)\/)|\.(?:md|css)$/i;
const nonImportGoRules = [
  { test: path => path.startsWith('docs/schemas/'), packages: ['./internal/cli'], reason: 'schema validation tests' },
  { test: path => path === 'site/package-lock.json', packages: ['./internal/cli'], reason: 'warm lockfile content tests' },
  { test: path => path.startsWith('docs/packaging/'), packages: ['./internal/onboarding'], reason: 'packaging manifest tests' },
  { test: path => path.startsWith('npm/'), packages: ['./internal/onboarding'], reason: 'npm launcher and packaging tests' },
  { test: path => path === 'internal/onboarding/SKILL.md', packages: ['./internal/onboarding'], reason: 'embedded skill resource', reverse: true },
  { test: path => path === 'internal/proxy/fleet.html', packages: ['./internal/proxy'], reason: 'embedded fleet dashboard', reverse: true },
  { test: path => path.startsWith('cmd/arboveil/'), packages: ['./cmd/arboveil', './internal/cli'], reason: 'CLI binary and command tests', reverse: true },
  { test: path => path === 'README.md', packages: ['.'], reason: 'README contributor promise link check', rootOnly: true },
];

export function normalizeDir(filePath) {
  const dir = dirname(filePath).replaceAll('\\', '/');
  return dir === '.' ? '.' : `./${dir}`;
}

export function parseJsonStream(raw) {
  const objects = [];
  let depth = 0;
  let start = -1;
  let inString = false;
  let escaped = false;
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (inString) {
      if (escaped) escaped = false;
      else if (ch === '\\') escaped = true;
      else if (ch === '"') inString = false;
      continue;
    }
    if (ch === '"') {
      inString = true;
      continue;
    }
    if (ch === '{') {
      if (depth === 0) start = i;
      depth++;
    } else if (ch === '}') {
      depth--;
      if (depth === 0 && start !== -1) {
        objects.push(JSON.parse(raw.slice(start, i + 1)));
        start = -1;
      }
    }
  }
  return objects;
}

export function toPackageDir(importPath, mod = modulePath) {
  if (importPath === mod) return '.';
  if (importPath.startsWith(`${mod}/`)) return `./${importPath.slice(mod.length + 1)}`;
  return null;
}

export function buildGoGraph(rawOrPackages, mod = modulePath) {
  const list = typeof rawOrPackages === 'string' ? parseJsonStream(rawOrPackages) : rawOrPackages;
  const packages = new Set();
  const testPackages = new Set();
  const reverseDeps = new Map();

  for (const pkg of list) {
    if (!pkg || typeof pkg.ImportPath !== 'string') continue;
    const isSyntheticTestMain = pkg.ImportPath.endsWith('.test') && !pkg.ForTest;
    if (isSyntheticTestMain) continue;
    const ownerImport = pkg.ForTest || pkg.ImportPath.replace(/_test$/, '');
    const ownerDir = toPackageDir(ownerImport, mod);
    if (!ownerDir) continue;
    packages.add(ownerDir);
    if ((pkg.TestGoFiles?.length ?? 0) + (pkg.XTestGoFiles?.length ?? 0) > 0) {
      testPackages.add(ownerDir);
    }
    for (const dep of pkg.Deps ?? []) {
      const depDir = toPackageDir(dep, mod);
      if (!depDir || depDir === ownerDir) continue;
      if (!reverseDeps.has(depDir)) reverseDeps.set(depDir, new Set());
      reverseDeps.get(depDir).add(ownerDir);
    }
  }

  const sortedPackages = [...packages].sort(byPath);
  const reverseImporters = dir => {
    const visited = new Set([dir]);
    const queue = [dir];
    while (queue.length) {
      const current = queue.shift();
      for (const next of reverseDeps.get(current) ?? []) {
        if (!visited.has(next)) {
          visited.add(next);
          queue.push(next);
        }
      }
    }
    return [...visited].sort(byPath);
  };

  return {
    packages: sortedPackages,
    packageSet: packages,
    testPackages,
    reverseDeps,
    reverseImporters,
  };
}

export function loadGoGraph({ run, cwd, workers }) {
  try {
    const raw = run('go', ['list', '-deps', '-test', '-json', './...'], cwd, 'utf8', undefined, workers, false);
    const graph = buildGoGraph(raw);
    return graph.packages.length ? graph : null;
  } catch {
    return null;
  }
}

export function collectFinishSelection({ git, readBlob, env, changed, staged, isWorkingRegularFile, readFile }) {
  const explicit = env.ARBOVEIL_CHECK_BASE;
  let selectionBase = null;
  let selectionAvailable = false;
  let selectionReason = '';

  try {
    if (explicit && explicit !== 'HEAD') {
      if (explicit === 'HEAD^1') {
        selectionBase = git('rev-parse', '--verify', 'HEAD^1').trim();
        selectionAvailable = /^[a-f0-9]{40}$/.test(selectionBase);
      } else if (/^[a-f0-9]{40}$/.test(explicit)) {
        const objType = git('cat-file', '-t', explicit).trim();
        if (objType === 'commit') {
          const mb = git('merge-base', '--all', explicit, 'HEAD').trim();
          if (/^[a-f0-9]{40}$/.test(mb)) {
            selectionBase = mb;
            selectionAvailable = true;
          } else {
            selectionReason = `ambiguous merge base with ${explicit}`;
          }
        } else {
          selectionReason = `comparison base ${explicit} is ${objType}, not a commit`;
        }
      } else {
        selectionReason = `unsupported comparison base ${explicit}`;
      }
    } else {
      const refs = git('for-each-ref', '--format=%(refname)', 'refs/remotes/origin/main', 'refs/heads/main')
        .split('\n')
        .filter(Boolean);
      const target = ['refs/remotes/origin/main', 'refs/heads/main'].find(ref => refs.includes(ref));
      if (!target) {
        selectionReason = 'missing main ref for merge-base selection';
      } else {
        const mb = git('merge-base', '--all', target, 'HEAD').trim();
        if (/^[a-f0-9]{40}$/.test(mb)) {
          selectionBase = mb;
          selectionAvailable = true;
        } else {
          selectionReason = `ambiguous merge base with ${target}`;
        }
      }
    }
  } catch (error) {
    selectionReason = `unavailable merge base: ${error.message.split('\n')[0]}`;
  }

  const selectionPaths = new Set(changed);
  const removedPaths = new Set();
  const snapshotDisagreePaths = new Set();

  if (selectionAvailable && selectionBase) {
    const splitZ = (...args) => git(...args).split('\0').filter(Boolean);
    for (const path of splitZ('diff', '--no-renames', '--name-only', '-z', '--diff-filter=ACDMRT', selectionBase, 'HEAD', '--')) {
      selectionPaths.add(path);
    }
    for (const path of splitZ('diff', '--no-renames', '--name-only', '-z', '--diff-filter=D', selectionBase, '--')) {
      removedPaths.add(path);
      selectionPaths.add(path);
    }
  } else {
    for (const path of changed) {
      if (!isWorkingRegularFile(path) && !staged.get(path)) removedPaths.add(path);
    }
  }

  // When staged and working bytes disagree, widen rather than claiming working tests checked staged bytes.
  for (const [path, oid] of staged) {
    const hasWork = isWorkingRegularFile(path);
    if (!oid) {
      if (hasWork) snapshotDisagreePaths.add(path);
      continue;
    }
    if (!hasWork) {
      snapshotDisagreePaths.add(path);
      continue;
    }
    const blob = readBlob(oid);
    const work = readFile(path);
    if (!work || !blob.equals(work)) snapshotDisagreePaths.add(path);
  }

  return {
    selectionBase,
    selectionAvailable,
    selectionReason,
    selectionPaths: [...selectionPaths].sort(byPath),
    removedPaths: [...removedPaths].sort(byPath),
    snapshotDisagreePaths: [...snapshotDisagreePaths].sort(byPath),
  };
}

export function selectFinishPlan({
  base,
  full,
  broadFlag = false,
  env = process.env,
  workers,
  changed,
  staged,
  files,
  testEdits,
  selectionBase = null,
  selectionAvailable = false,
  selectionReason = '',
  selectionPaths = [],
  removedPaths = [],
  snapshotDisagreePaths = [],
  goGraph = null,
  siteModulesInstalled = false,
  buildTargets,
}) {
  const mode = full ? 'full' : 'finish';
  const sortedSelection = [...new Set(selectionPaths)].sort(byPath);
  const sortedRemoved = [...new Set(removedPaths)].sort(byPath);
  const sortedDisagree = [...new Set(snapshotDisagreePaths)].sort(byPath);
  const fallbackReasons = [];

  if (full) fallbackReasons.push('full local check');
  if (broadFlag || env.ARBOVEIL_CHECK_BROAD === '1') fallbackReasons.push('manual broad override');
  if (env.GITHUB_ACTIONS === 'true') fallbackReasons.push('CI always runs broad verification');
  if (!selectionAvailable) fallbackReasons.push(selectionReason || 'unavailable merge base');
  if (selectionAvailable && sortedSelection.length === 0) fallbackReasons.push('empty change selection');
  if (sortedDisagree.length > 0) fallbackReasons.push(`staged and working snapshots disagree: ${sortedDisagree.join(', ')}`);

  const broadTriggers = sortedSelection.filter(path => broadTriggerPattern.test(path));
  if (broadTriggers.length) {
    fallbackReasons.push(`shared tooling or workflow change: ${broadTriggers.join(', ')}`);
  }

  const goReasons = [];
  const goReasonSet = new Set();
  const addGoReason = (target, reason) => {
    const key = `${target}: ${reason}`;
    if (!goReasonSet.has(key)) {
      goReasonSet.add(key);
      goReasons.push(key);
    }
  };
  const selectedGoPackages = new Set();
  let needsGoGuards = false;
  let verifierTests = false;
  let impeccableTest = false;
  let siteTests = false;
  let sawPendingNote = false;
  const omissions = [];
  const unknownPaths = [];

  if (fallbackReasons.length === 0) {
    for (const path of sortedSelection) {
      let matched = false;

      if (path.endsWith('.go')) {
        matched = true;
        needsGoGuards = true;
        const dir = normalizeDir(path);
        if (!goGraph) {
          fallbackReasons.push('Go package graph unavailable');
        } else if (!goGraph.packageSet.has(dir)) {
          fallbackReasons.push(`Go package missing or removed: ${dir} (${path})`);
        } else if (path.endsWith('_test.go')) {
          selectedGoPackages.add(dir);
          addGoReason(dir, `changed test ${path}`);
        } else {
          for (const rev of goGraph.reverseImporters(dir)) {
            selectedGoPackages.add(rev);
            addGoReason(rev, rev === dir ? `changed source ${path}` : `reverse importer of ${dir} (${path})`);
          }
        }
      }

      for (const rule of nonImportGoRules) {
        if (!rule.test(path)) continue;
        matched = true;
        if (!rule.rootOnly) needsGoGuards = true;
        if (!goGraph) {
          fallbackReasons.push('Go package graph unavailable');
        } else {
          for (const pkg of rule.packages) {
            if (!goGraph.packageSet.has(pkg)) {
              fallbackReasons.push(`non-import Go target missing: ${pkg} (${path})`);
              continue;
            }
            if (rule.reverse) {
              for (const rev of goGraph.reverseImporters(pkg)) {
                selectedGoPackages.add(rev);
                addGoReason(rev, rev === pkg ? `${rule.reason} (${path})` : `reverse importer of ${pkg} (${path})`);
              }
            } else {
              selectedGoPackages.add(pkg);
              addGoReason(pkg, `${rule.reason} (${path})`);
            }
          }
        }
      }

      if (path.startsWith('internal/') && path.includes('/testdata/')) {
        matched = true;
        const dir = normalizeDir(path.slice(0, path.indexOf('/testdata/') + 1));
        if (!goGraph || !goGraph.packageSet.has(dir)) {
          fallbackReasons.push(`testdata owner unclear: ${path}`);
        } else {
          selectedGoPackages.add(dir);
          addGoReason(dir, `changed testdata ${path}`);
        }
      } else if (path.startsWith('testdata/')) {
        matched = true;
        fallbackReasons.push(`shared root testdata changed: ${path}`);
      }

      if (pendingNotePattern.test(path)) {
        matched = true;
        sawPendingNote = true;
      } else if (siteSharedInputPattern.test(path)) {
        matched = true;
        siteTests = true;
      }

      if (verifierInputPattern.test(path)) {
        matched = true;
        verifierTests = true;
      }

      if (impeccableInputPattern.test(path)) {
        matched = true;
        impeccableTest = true;
      }

      if (!matched) unknownPaths.push(path);
    }

    if (sortedRemoved.length > 0) {
      siteTests = true;
    }

    if (unknownPaths.length > 0) {
      fallbackReasons.push(`unclassified path: ${unknownPaths.join(', ')}`);
    }

    if (needsGoGuards && goGraph) {
      for (const guardPkg of ['.', './internal/daemon/internal/state']) {
        if (!goGraph.packageSet.has(guardPkg)) {
          fallbackReasons.push(`required Go guard package missing: ${guardPkg}`);
        } else {
          selectedGoPackages.add(guardPkg);
          addGoReason(guardPkg, guardPkg === '.' ? 'root policy guards' : 'single-state-writer guard');
        }
      }
    }

    if (fallbackReasons.length === 0 && !selectedGoPackages.size && !verifierTests && !impeccableTest && !siteTests && !sawPendingNote) {
      fallbackReasons.push('empty test selection');
    }
  }

  const fallback = fallbackReasons.length > 0;
  const targets = buildTargets({ changed, staged, files, hook: false, widened: false, wideTriggers: [] });
  const pendingNoteOnly = Boolean(!fallback && sawPendingNote && !siteTests);

  let goPackages;
  let goVet;
  let goCompile;
  let goSkip;
  if (fallback) {
    goPackages = ['./...'];
    goVet = true;
    goCompile = true;
    goSkip = full ? '' : defaultSkipPattern;
    goReasons.length = 0;
    goReasons.push(...fallbackReasons.sort(byPath));
    verifierTests = true;
    impeccableTest = true;
    siteTests = full || (siteModulesInstalled && sortedSelection.some(path => path.startsWith('site/')));
  } else {
    goPackages = [...selectedGoPackages].sort(byPath);
    goVet = goPackages.length > 0;
    goCompile = goPackages.length > 0;
    goSkip = defaultSkipPattern;
    if (!goPackages.length) {
      goReasons.push('no Go or Go-consumer paths changed');
      omissions.push('go: no Go or Go-consumer paths changed');
    }
    if (!verifierTests) omissions.push('verifierTests: no verifier, host, or proposal helper paths changed');
    if (!impeccableTest) omissions.push('impeccableTest: no Impeccable skill or check paths changed');
    if (!siteTests) {
      omissions.push(pendingNoteOnly
        ? 'siteTests: pending-only site touch; validated by scripts/proposal.mjs'
        : 'siteTests: no site or shared site input paths changed');
    }
  }

  const reasons = fallback
    ? [...new Set(fallbackReasons)].sort(byPath)
    : ['selective finish check', ...(pendingNoteOnly ? ['pending-only site touch routed to proposal check'] : [])];
  if (testEdits.length && env.ALLOW_TEST_EDITS !== '1') {
    reasons.push(`blocked existing test edits: ${testEdits.join(', ')}`);
  }

  return {
    mode,
    base,
    selectionBase,
    workers,
    widened: false,
    fallback,
    fallbackReasons: [...new Set(fallbackReasons)].sort(byPath),
    cleanHook: false,
    checkAllScripts: true,
    testEdits,
    reasons,
    omissions: omissions.sort(byPath),
    exclusions: ['.agents/skills/**', '**/testdata/**'],
    targets,
    go: {
      gofmt: [],
      staticGuards: false,
      vet: goVet,
      compile: goCompile,
      packages: goPackages,
      skip: goSkip,
      reasons: goReasons.sort(byPath),
    },
    suites: {
      proposal: !(env.GITHUB_ACTIONS === 'true' && env.ARBOVEIL_CHECK_BASE),
      verifierTests,
      impeccableTest,
      siteTests,
      pendingNoteOnly,
    },
  };
}
