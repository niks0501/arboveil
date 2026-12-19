import assert from 'node:assert/strict'
import test from 'node:test'
import { limits, reviews, fixes, pins, hostChecks } from './index.mjs'
import { readSources, validateLimits } from './check.mjs'

const sources = readSources()
const old = 'v0.1.0'
const current = 'v0.2.0'
const forKey = (rows, key, version = current) => rows.find(row => row.key === key && row.version === version)

test('reader can follow a command warning and a historical fix to the right release', () => {
  const report = validateLimits({ sources })
  assert.equal(report.find(r => r.version === current).firstFixes, 8)
  const trace = reviews.find(r => r.kind === 'command' && r.name === 'trace' && r.version === current)
  const linked = trace.keys.map(key => forKey(limits, key, current))
  assert.ok(linked.some(r => r.impact.includes('200') && r.guides.includes('troubleshooting/')))
  assert.ok(linked.some(r => r.key === 'redaction' && r.fixed === null))
  const warning = forKey(limits, 'trace-privacy', old)
  assert.equal(warning.fixed, current)
  assert.ok(warning.fixEvidence.every(path => sources[current].files.has(path)))
  assert.equal(forKey(limits, 'trace-privacy'), undefined)
  assert.equal(forKey(limits, 'bypass-result', old), undefined)
  assert.ok(forKey(limits, 'bypass-result').guides.includes(''))
})

test('development checks never certify a release or assign a startup defect to v0.1.0', () => {
  assert.equal(fixes.filter(f => f.developmentOnly).length, 1)
  assert.equal(forKey(limits, 'codex-scope', old), undefined)
  assert.equal(forKey(limits, 'codex-scope').fixed, null)
  assert.equal(hostChecks.length, 8)
  for (const check of hostChecks) {
    assert.ok(check.developmentOnly && sources[current].changes.has(check.build))
    assert.ok(!Object.values(pins).includes(check.build))
  }
})

function rejects(name, mutate, reason) {
  test(name, () => {
    const input = structuredClone({ rows: limits, mappings: reviews, resolutions: fixes, versions: Object.keys(pins) })
    mutate(input)
    assert.throws(() => validateLimits({ ...input, sources }), reason)
  })
}

for (const kind of ['feature', 'command', 'flag', 'setting']) {
  rejects(`rejects missing ${kind} review`, ({ mappings }) => {
    mappings.splice(mappings.findIndex(r => r.kind === kind), 1)
  }, new RegExp(`${kind} reviews`))
}
rejects('rejects missing historical record', input => {
  input.rows = input.rows.filter(row => row.key !== 'slug-lease')
}, /missing limit slug-lease/)
rejects('rejects an unreviewed additional release', ({ versions }) => versions.push('v0.3.0'), /release set/)
rejects('rejects reused review from another release', ({ mappings }) => {
  mappings.find(r => r.version === current).reviewed = pins[old]
}, /stale review/)
rejects('rejects carried-over evidence from another release', ({ rows }) => {
  forKey(rows, 'old-agents', old).evidence = ['internal/onboarding/startup.go']
}, /missing evidence/)
rejects('rejects stale snapshot', ({ rows }) => { rows[0].reviewed = pins[old] }, /stale snapshot/)
rejects('rejects invalid check date', ({ rows }) => { rows[0].checked = '2026-02-30' }, /check date/)
rejects('rejects missing workaround', ({ rows }) => { rows[0].workaround = ' ' }, /missing workaround/)
rejects('rejects an unconfirmed plan as a status', ({ rows }) => { rows[0].status = 'Planned' }, /unreviewed status/)
rejects('rejects broken guide and anchor paths', ({ rows }) => { rows[0].guides = ['../missing/'] }, /broken guide/)
rejects('rejects duplicate anchors', ({ rows }) => { rows[0].id = rows[1].id }, /duplicate/)
rejects('rejects stale command links', ({ rows }) => { rows[0].commands.push('unknown') }, /unknown command/)
rejects('rejects invented fixed versions, including real but unrelated releases', ({ rows }) => {
  forKey(rows, 'redis-slots', old).fixed = current
}, /incorrect first fix/)
rejects('rejects missing first fix', ({ rows }) => { forKey(rows, 'slug-lease', old).fixed = null }, /incorrect first fix/)
rejects('rejects moving the first fix earlier than its commit', ({ resolutions }) => {
  resolutions[0].version = old
}, /commit not introduced/)
rejects('rejects an unrelated commit within the right release', ({ resolutions }) => {
  resolutions[0].commit = pins[current]
}, /not changed by/)
rejects('rejects a missing pre-release correction', input => {
  input.resolutions = input.resolutions.filter(fix => !fix.developmentOnly)
}, /missing or unknown fix/)
