import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { pins, limits, reviews, fixes } from './index.mjs'
import review from '../automation/review.json' with { type: 'json' }

const root = fileURLToPath(new URL('../../', import.meta.url))
const git = (...args) => execFileSync('git', ['--no-replace-objects', ...args], { cwd: root, encoding: 'utf8', windowsHide: true }).trimEnd()
const routes = new Set(['', 'agents/', 'install/', 'guides/', 'troubleshooting/', 'reference/'])
const statuses = new Set(['By design', 'Requires setup', 'Not supported', 'Configurable default', 'Bounded history',
  'Known issue', 'Unavailable channel', 'Not verified'])

function settings(source) {
  const keys = []
  for (const [, type, body] of source.matchAll(/type (\w*)Config struct \{([^}]+)\}/g)) {
    const prefix = { Service: 'services.<name>', SharedService: 'shared_services.<name>' }[type] ?? type.toLowerCase()
    for (const [, name] of body.matchAll(/toml:"(\w+)/g)) {
      keys.push(prefix ? `${prefix}.${name}` : name)
    }
  }
  return keys
}

function commands(show) {
  const cli = show('cli')
  const roots = [...cli.matchAll(/sub == "([a-z]+)"|case "([a-z]+)":\s*cmdErr = r\.cmd/g)].map(m => m[1] ?? m[2])
  const cases = text => [...text.matchAll(/^\tcase "([a-z-]+)"/gm)].map(m => m[1])
  const children = {
    wt: cases(show('wt').split('func (r *Runner) cmdWTNew')[0]),
    hook: cases(show('hook').split('switch event {')[1].split('default:')[0]),
    daemon: [...show('daemon').matchAll(/args\[i\] == "([a-z]+)"/g)].map(m => m[1]),
    db: [show('database').match(/args\[0\] != "(\w+)"/)[1]],
  }
  if (roots.includes('bypass')) children.bypass = cases(show('bypass'))
  if (roots.includes('skill')) {
    const skill = show('skill')
    children.skill = skill.match(/case (".+"):/)[1].replaceAll('"', '').split(', ')
    if (skill.includes('args[0] == "help"')) children.skill.push('help')
  }
  // A command can be named again outside dispatch, as exec is by the compact flag check.
  return [...new Set(roots)].flatMap(name => children[name]?.map(child => `${name} ${child}`) ?? name)
}

export function readSources(versions = pins, predecessors = {}, proposed) {
  const sources = {}
  let previous
  for (const [version, pin] of Object.entries(versions)) {
    if (version !== proposed) assert.equal(git('rev-parse', '--verify', `refs/tags/${version}^{commit}`), pin, `moved tag ${version}`)
    const files = new Set(git('ls-tree', '-r', '--name-only', pin).split('\n'))
    const show = path => git('show', `${pin}:${path}`)
    const changes = new Map()
    const parent = versions[predecessors[version]] ?? previous
    if (parent) {
      const log = git('log', '--format=@%H', '--name-only', `${parent}..${pin}`)
      for (const block of log.split('@').slice(1)) {
        const [commit, ...paths] = block.trim().split('\n')
        changes.set(commit, new Set(paths))
      }
    }
    const cli = git('grep', '-h', '-E', '"--|fs\\.(Bool|Func|StringVar)', pin, '--', 'internal/cli/*.go', ':!*_test.go')
    const flags = new Set([...cli.matchAll(/"(--[a-z-]*)(?:=|")/g)].map(m => m[1]))
    for (const [, name] of cli.matchAll(/fs\.(?:Bool|Func|StringVar)\([^"\n]*"([a-z-]+)"/g)) flags.add(`--${name}`)
    sources[version] = {
      files, changes, flags, date: git('show', '-s', '--format=%cs', pin),
      commands: commands(name => show(`internal/cli/${name}.go`)),
      settings: settings(show('internal/config/config.go')),
    }
    previous = pin
  }
  return sources
}

function unique(list, context) {
  assert.ok(Array.isArray(list) && list.length, `${context}: empty list`)
  assert.equal(new Set(list).size, list.length, `${context}: duplicate`)
}

function same(actual, expected, context) {
  assert.deepEqual(actual.toSorted(), expected.toSorted(), context)
}

function evidence(paths, source, context) {
  unique(paths, context)
  for (const path of paths) assert.ok(source.files.has(path), `${context}: missing evidence ${path}`)
}

function checkFixes(records, sources, versions, locks) {
  unique(records.map(f => f.commit), 'fix commits')
  for (const fix of records) {
    const context = `first fix for ${fix.key}`
    const first = Object.keys(versions).find(version => sources[version].changes.has(fix.commit))
    assert.ok(first && first === fix.version, `${context}: commit not introduced in ${fix.version}`)
    const source = sources[first]
    evidence(fix.evidence, source, context)
    for (const path of fix.evidence) {
      assert.ok(source.changes.get(fix.commit).has(path), `${context}: ${path} not changed by ${fix.commit}`)
    }
    assert.equal(fix.developmentOnly, fix.key === 'codex-scope', `${context}: wrong release scope`)
  }
  for (const version of Object.keys(versions)) {
    const expected = locks[version]?.fix
    assert.ok(Array.isArray(expected), `${version}: missing independent fix checklist`)
    if (expected.length) unique(expected, `${version}: expected fix keys`)
    same(records.filter(f => f.version === version).map(f => f.key), expected, `${version}: missing or unknown fix`)
  }
}

export function validateLimits({ rows = limits, mappings = reviews, resolutions = fixes,
  snapshots = pins, predecessors = {}, sources = readSources(snapshots, predecessors), versions = Object.keys(snapshots), expectedReviews = reviews, locks = review.releases } = {}) {
  const tags = Object.keys(snapshots)
  same(versions, tags, 'release set differs from the reviewed limits snapshots')
  unique(rows.map(r => r.id), 'limit ids')
  same([...new Set(rows.map(r => r.version))], tags, 'limit versions')
  same([...new Set(mappings.map(r => r.version))], tags, 'review versions')
  checkFixes(resolutions, sources, snapshots, locks)
  const report = []
  for (const version of tags) {
    const source = sources[version]
    const selected = rows.filter(r => r.version === version)
    const byKey = new Map(selected.map(row => [row.key, row]))
    const checks = mappings.filter(r => r.version === version)
    const names = kind => checks.filter(r => r.kind === kind).map(r => r.name)
    same(names('command'), source.commands, `${version}: command reviews do not match dispatch`)
    same(names('setting'), source.settings, `${version}: setting reviews do not match TOML`)
    for (const kind of ['feature', 'flag']) {
      const expected = expectedReviews.filter(r => r.version === version && r.kind === kind)
      same(names(kind), expected.map(r => r.name), `${version}: ${kind} reviews`)
    }
    const flagNames = new Set(names('flag').map(name => name.split(' ').at(-1)))
    same([...flagNames], [...source.flags], `${version}: flag reviews do not match CLI options`)
    const covered = new Set()
    for (const review of checks) {
      const context = `${version} ${review.kind} ${review.name}`
      assert.ok(['command', 'setting', 'feature', 'flag'].includes(review.kind), `${context}: unknown review type`)
      assert.equal(review.reviewed, snapshots[version], `${context}: stale review`)
      unique(review.keys, context)
      for (const key of review.keys) {
        assert.ok(byKey.has(key), `${context}: missing limit ${key}`)
        if (review.kind === 'feature') covered.add(key)
      }
      if (review.kind === 'command') {
        same(review.keys, selected.filter(r => r.commands.includes(review.name)).map(r => r.key), `${context}: inconsistent links`)
      }
    }
    same([...covered], selected.map(r => r.key), `${version}: limits without feature review`)
    for (const row of selected) {
      const context = `${version} ${row.key}`
      assert.match(row.key, /^[a-z][a-z0-9-]*$/)
      assert.equal(row.id, `${row.key}-${version.replaceAll('.', '-')}`, `${context}: bad anchor`)
      assert.equal(row.reviewed, snapshots[version], `${context}: stale snapshot`)
      assert.ok(statuses.has(row.status), `${context}: unreviewed status`)
      assert.match(row.checked, /^\d{4}-\d{2}-\d{2}$/)
      const day = new Date(`${row.checked}T00:00:00Z`)
      assert.ok(Number.isFinite(+day) && day.toISOString().startsWith(row.checked) && row.checked >= source.date &&
        row.checked <= new Date().toISOString().slice(0, 10), `${context}: stale or invalid check date`)
      for (const field of ['topic', 'impact', 'workaround', 'followup']) {
        assert.ok(typeof row[field] === 'string' && row[field].trim(), `${context}: missing ${field}`)
      }
      evidence(row.evidence, source, context)
      unique(row.guides, context)
      unique(row.commands, context)
      for (const guide of row.guides) assert.ok(routes.has(guide), `${context}: broken guide ${guide}`)
      for (const cmd of row.commands) assert.ok(source.commands.includes(cmd), `${context}: unknown command ${cmd}`)
      const fix = resolutions.find(f => f.key === row.key && !f.developmentOnly)
      assert.equal(row.fixed, fix?.version ?? null, `${context}: incorrect first fix`)
      same(row.fixEvidence, fix?.evidence ?? [], `${context}: incorrect fix evidence`)
      if (fix) {
        assert.ok(row.status === 'Known issue' && tags.indexOf(version) < tags.indexOf(fix.version), `${context}: invalid affected release`)
        assert.ok(row.evidence.includes(fix.evidence[0]), `${context}: fix does not match the affected source`)
      }
    }
    report.push({ version, limits: selected.length, commands: source.commands.length, settings: source.settings.length,
      flags: names('flag').length, features: names('feature').length, firstFixes: resolutions.filter(f => f.version === version).length })
  }
  for (const fix of resolutions) {
    assert.ok(rows.some(row => row.key === fix.key && (fix.developmentOnly ? row.version === fix.version : row.fixed === fix.version)),
      `${fix.key}: fix without reviewed limit`)
  }
  return report
}

if (import.meta.main) {
  const versions = process.argv.slice(2)
  console.log(JSON.stringify(validateLimits(versions.length ? { versions } : {}), null, 2))
}
