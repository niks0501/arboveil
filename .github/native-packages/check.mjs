// Install guide contract: check the published commands on disposable hosted machines only.
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, readdirSync, writeFileSync } from 'node:fs'
import { join, delimiter } from 'node:path'

const previous = { version: '0.2.0', scoop: 'd1e5b02349b0e2afe2c4d019cd89dc59c2879738', brew: '6ed09e1f38e173cc0048d17c6b280346a1ae7987' }
const current = { version: '0.2.2', guide: '3', scoop: 'b19ae6ce4c8f4c48f8f5630da3dfa7fa895d0b46', brew: 'b72c0b01192443fb08f82d7c8ed7268204168af2' }
const review = JSON.parse(readFileSync('site/automation/review.json')).releases
const scenario = process.argv[2]
const { RUNNER_ENVIRONMENT, RUNNER_TEMP, RUNNER_OS, RUNNER_ARCH, ImageVersion } = process.env
assert.equal(RUNNER_ENVIRONMENT, 'github-hosted')
assert.ok(['fresh', 'upgrade'].includes(scenario))
const windows = process.platform === 'win32'
const os = windows ? 'windows' : process.platform
const cpu = { X64: 'amd64', ARM64: 'arm64' }[RUNNER_ARCH]
assert.ok(cpu && process.arch.toUpperCase() === RUNNER_ARCH)
console.log({ scenario, RUNNER_OS, RUNNER_ARCH, ImageVersion, os, cpu })
console.log('Not checked: stale feed refresh, persistent or GUI PATH, Gatekeeper, agent discovery or other CPUs.')
const root = mkdtempSync(join(RUNNER_TEMP, 'packages-'))
const home = join(root, 'home')
const project = join(root, 'project')
mkdirSync(home)
mkdirSync(project)
process.chdir(project)
Object.assign(process.env, {
  HOME: home, USERPROFILE: home, XDG_CONFIG_HOME: join(home, '.config'),
  HOMEBREW_NO_ANALYTICS: '1', HOMEBREW_NO_AUTO_UPDATE: '1', HOMEBREW_NO_INSTALL_CLEANUP: '1',
  HOMEBREW_CACHE: join(root, 'cache'), GIT_TERMINAL_PROMPT: '0',
})

function run(program, ...args) {
  console.log('$', program, ...args)
  const output = execFileSync(program, args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'] }).trim()
  console.log(output)
  return output
}
const git = (...args) => run('git', ...args)
const hash = data => createHash('sha256').update(data).digest('hex')
const manager = windows ? 'scoop' : 'brew'
const url = `https://github.com/niks0501/${windows ? 'scoop' : 'homebrew'}-arboveil`
const name = windows ? 'arboveil/arboveil' : 'niks0501/arboveil/arboveil'
const pkg = (...args) => windows ? run('pwsh', '-NoProfile', '-Command', `scoop ${args.join(' ')}`) : run('brew', ...args)
const install = () => pkg('install', name)
const update = () => windows ? pkg('update', 'arboveil') : pkg('upgrade', name)
assert.equal(git('ls-remote', url, 'HEAD').split(/\s/)[0], current[manager], 'Review the new public feed before running')

let feed, bin
if (windows) {
  const scoop = process.env.SCOOP = join(root, 'scoop')
  const core = join(scoop, 'apps', 'scoop', 'current')
  git('clone', '--depth=1', '--branch=v0.6.0', 'https://github.com/ScoopInstaller/Scoop', core)
  assert.equal(git('-C', core, 'rev-parse', 'HEAD'), 'e6aa3b366bdee8ed138c1e0f7b85192ebdd35d0f')
  // Keep Add-Path's process update, but never persist the shim directory in the registry.
  const system = join(core, 'lib', 'system.ps1')
  const source = readFileSync(system, 'utf8')
  const persist = 'Set-EnvVar -Name $TargetEnvVar -Value ((@($Path) + $strippedPath) -join \';\') -Global:$Global'
  assert.ok(source.includes(persist))
  writeFileSync(system, source.replace(persist, `if ($Global -or $TargetEnvVar -ne 'PATH') { throw 'Unexpected environment change' }`))
  bin = join(scoop, 'shims')
  mkdirSync(bin)
  mkdirSync(join(scoop, 'buckets'))
  process.env.PATH = [join(core, 'bin'), bin, process.env.PATH].join(delimiter)
  pkg('config', 'last_update', new Date().toISOString())
  pkg('--version')
  pkg('bucket', 'add', 'arboveil', url)
  feed = join(scoop, 'buckets', 'arboveil')
} else {
  pkg('--version')
  bin = join(pkg('--prefix'), 'bin')
  feed = join(pkg('--repository'), 'Library', 'Taps', 'niks0501', 'homebrew-arboveil')
  assert.ok(!existsSync(feed))
  if (scenario === 'upgrade') git('clone', url, feed)
}
const exe = windows ? 'arboveil.exe' : 'arboveil'
assert.ok(!existsSync(join(bin, exe)))

function release({ version }) {
  const base = `https://github.com/niks0501/arboveil/releases/download/v${version}`
  const archive = `arboveil_${version}_${os}_${cpu}.${windows ? 'zip' : 'tar.gz'}`
  const download = file => run('curl', '-fsSL', '-o', join(root, file), `${base}/${file}`)
  download('SHA256SUMS')
  const sums = readFileSync(join(root, 'SHA256SUMS'))
  assert.equal(hash(sums), review[`v${version}`].sums)
  const matches = sums.toString().split(/\r?\n/).filter(line => line.endsWith(`  ${archive}`))
  assert.equal(matches.length, 1)
  download(archive)
  const digest = hash(readFileSync(join(root, archive)))
  assert.equal(matches[0], `${digest}  ${archive}`)
  const dir = join(root, version)
  mkdirSync(dir)
  run(windows ? join(process.env.SystemRoot, 'System32', 'tar.exe') : 'tar', '-xf', join(root, archive), '-C', dir, exe)
  const executable = hash(readFileSync(join(dir, exe)))
  console.log({ archive, digest, executable })
  return { url: `${base}/${archive}`, digest, executable }
}

function verify(pin, expected) {
  const { version } = pin
  assert.equal(git('-C', feed, 'rev-parse', 'HEAD'), pin[manager])
  git('-C', feed, 'diff', '--exit-code', 'HEAD', '--', windows ? 'arboveil.json' : 'Formula/arboveil.rb')
  let installed
  if (windows) {
    const manifest = JSON.parse(readFileSync(join(feed, 'arboveil.json')))
    assert.equal(manifest.version, version)
    assert.equal(manifest.bin, exe)
    assert.deepEqual(manifest.architecture[cpu === 'amd64' ? '64bit' : cpu], { url: expected.url, hash: expected.digest })
    assert.equal(run('pwsh', '-NoProfile', '-Command', '(Get-Command arboveil).Source'), join(bin, exe))
    installed = join(process.env.SCOOP, 'apps', 'arboveil', 'current', exe)
    const target = readFileSync(join(bin, 'arboveil.shim'), 'utf8').match(/path = "([^"]+)"/i)
    assert.equal(realpathSync(target[1]), realpathSync(installed))
  } else {
    const [formula] = JSON.parse(pkg('info', '--json=v2', name)).formulae
    assert.equal(formula.versions.stable, version)
    assert.equal(formula.urls.stable.url, expected.url)
    assert.equal(formula.urls.stable.checksum, expected.digest)
    assert.equal(run('which', exe), join(bin, exe))
    installed = join(pkg('--cellar', name), version, 'bin', exe)
    assert.equal(realpathSync(join(bin, exe)), realpathSync(installed))
  }
  assert.equal(hash(readFileSync(installed)), expected.executable)
  assert.equal(run('arboveil', '--version'), `arboveil ${version} (${os}/${cpu})`)
  assert.deepEqual(readdirSync(project), [])
  for (const file of ['.agents', '.claude', '.gemini', '.codex', '.antigravity', 'AGENTS.md', 'CLAUDE.md', 'GEMINI.md']) {
    assert.ok(!existsSync(join(home, file)), `Unexpected ${file}`)
  }
}

const latest = release(current)
if (scenario === 'upgrade') {
  const old = release(previous)
  git('-C', feed, 'fetch', 'origin', previous[manager])
  git('-C', feed, 'checkout', '--detach', previous[manager])
  install()
  verify(previous, old)
  console.log('Refresh local package metadata to reviewed public HEAD')
  git('-C', feed, 'checkout', '--detach', current[manager])
  update()
} else {
  install()
}
verify(current, latest)
console.log('Already current')
update()
verify(current, latest)
if (!windows) pkg('test', name)

const guides = ['.agents/skills', '.claude/skills', '.gemini/config/skills'].map(dir => join(home, dir, 'arboveil', 'SKILL.md'))
function status(state) {
  const report = JSON.parse(run('arboveil', 'skill', 'status', '--global', '--json'))
  assert.equal(report.bundled_version, current.guide)
  assert.deepEqual(report.copies.map(copy => copy.state), Array(3).fill(state))
  for (const guide of guides) {
    if (state === 'current') assert.equal(hash(readFileSync(guide)), report.bundled_sha256)
    else assert.ok(!existsSync(guide))
  }
}
status('missing')
run('arboveil', 'skill', 'install', '--global')
status('current')
run('arboveil', 'skill', 'uninstall', '--global')
status('missing')
