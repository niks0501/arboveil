// Opt-in external benchmark: include Windows CLI launch, unlike TestWarmCommands.
import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { once } from 'node:events';
import fs from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { setTimeout as sleep } from 'node:timers/promises';
import { promisify } from 'node:util';

const [binary, rounds = '12', candidate] = process.argv.slice(2);
assert.equal(process.platform, 'win32');
assert(binary && Number.isSafeInteger(+rounds) && +rounds > 0,
  'Usage: node bench/windows-lifecycle.mjs baseline.exe [rounds] [candidate.exe]');
const binaries = [binary, candidate].filter(Boolean).map(file => fs.realpathSync(file));
const now = () => performance.now();
const emit = row => console.log(JSON.stringify(row, (_, v) => typeof v === 'number' ? Math.round(v * 100) / 100 : v));
const run = promisify(execFile);
const root = fs.mkdtempSync(path.join(os.tmpdir(), 'arboveil-bench-'));
let retain = false;
let interrupted = false;
// Finish the current bounded operation and its rollback rather than abandoning a daemon.
process.on('SIGINT', () => { interrupted = true; });
const main = path.join(root, 'shop');
const golden = path.join(main, 'golden.sqlite');
const hash = () => createHash('sha256').update(fs.readFileSync(golden)).digest('hex');
const shops = ['login', 'cart', 'checkout', 'orders', 'receipts'].map(branch => ({ branch, dir: path.join(root, branch) }));
const env = {
  ...Object.fromEntries(['SystemRoot', 'ComSpec', 'PATH', 'WINDIR', 'PATHEXT', 'OS'].map(k => [k, process.env[k]])),
  HOME: root, USERPROFILE: root, TEMP: root, TMP: root, GIT_CONFIG_GLOBAL: 'NUL', GIT_CONFIG_NOSYSTEM: '1',
};
const same = (a, b) => assert.equal(path.relative(a, b), '');
const git = async (cwd, ...args) => (await run('git', args, { cwd, env, windowsHide: true, timeout: 30000 })).stdout.trim();

// Never begin the next phase (including recovery) while a sibling can still mutate state.
async function phase(items, width, fn) {
  for (let i = 0; i < items.length; i += width) {
    const results = await Promise.allSettled(items.slice(i, i + width).map(async item => fn(item)));
    const errors = results.filter(r => r.status === 'rejected').map(r => r.reason);
    if (errors.length) throw new AggregateError(errors, fn.name || 'benchmark phase');
  }
}

async function bind(port) {
  const server = net.createServer();
  server.listen(port, '127.0.0.1');
  await once(server, 'listening');
  const actual = server.address().port;
  server.close();
  await once(server, 'close');
  return actual;
}

function alive(pid) {
  assert(Number.isInteger(pid) && pid > 0);
  try { return process.kill(pid, 0); } catch (err) {
    if (err.code !== 'ESRCH') throw err;
    return false;
  }
}

async function exitTime(pid) {
  const deadline = now() + 10000;
  while (alive(pid)) {
    assert(now() < deadline, `PID ${pid} did not exit`);
    await sleep(2);
  }
  return now();
}

async function health(port, host, worktree, servicePort, db) {
  const req = http.get({ host: '127.0.0.1', port, path: '/health', headers: { Host: host },
    agent: false, signal: AbortSignal.timeout(10000) });
  const [response] = await once(req, 'response');
  let body = '';
  for await (const chunk of response) body += chunk;
  assert.equal(response.statusCode, 200);
  const result = JSON.parse(body);
  assert(result.ok && result.worktree === worktree && result.port === servicePort);
  same(result.db, db);
}

async function setup(proxy) {
  env.ARBOVEIL_PROXY_PORT = String(proxy);
  fs.mkdirSync(main);
  await git(main, 'init', '-b', 'main');
  for (const name of ['server.js', 'package.json']) {
    fs.copyFileSync(new URL(`../testdata/fixtures/node-sqlite/${name}`, import.meta.url), path.join(main, name));
  }
  const db = new DatabaseSync(golden);
  try { db.exec("CREATE TABLE notes (body TEXT); INSERT INTO notes VALUES ('seed')"); } finally { db.close(); }
  fs.writeFileSync(path.join(main, '.env'), 'DB_CONNECTION=sqlite\nDB_DATABASE=golden.sqlite\n');
  fs.writeFileSync(path.join(main, '.gitignore'), '.env\n.arboveil/\ngolden.sqlite\n');
  fs.writeFileSync(path.join(main, 'arboveil.toml'), `version = 2
project = "shop"
[proxy]
port = ${proxy}
[env]
files = [".env"]
default_policy = "copy-safe"
[services.api]
cmd = "node server.js"
ready = "http://127.0.0.1:\${PORT}/health"
route = "/"
[deps]
strategy = "none"
[database]
mode = "sqlite-backup"
env_key = "DB_DATABASE"
golden_path = "golden.sqlite"
[guard]
mail_sink = true
webhook_sink = true
block_live_keys = true
`);
  await git(main, 'add', 'server.js', 'package.json', '.gitignore', 'arboveil.toml');
  await git(main, '-c', 'user.name=Benchmark', '-c', 'user.email=bench@example.invalid', 'commit', '-m', 'Fixture');
  for (const { dir, branch } of shops) await git(main, 'worktree', 'add', '-b', branch, dir);
  return hash();
}

async function native(items, seed) {
  const row = {};
  let t = now();
  const apps = [];
  try {
    for (const shop of items) {
      const db = path.join(root, `${shop.branch}.sqlite`);
      const port = await bind(0);
      fs.copyFileSync(golden, db, fs.constants.COPYFILE_EXCL);
      apps.push({ ...shop, db, port });
    }
    row.setup = now() - t;
    t = now();
    await phase(apps, 5, async app => {
      const child = spawn(process.execPath, ['server.js'], { cwd: app.dir, windowsHide: true,
        stdio: ['ignore', 'pipe', 'ignore'], env: { ...env, PORT: app.port, DB_DATABASE: app.db, ARBOVEIL_WORKTREE: app.branch } });
      app.spawn = now() - t;
      app.child = child;
      app.closed = new Promise(resolve => child.once('close', resolve));
      const ready = new Promise((resolve, reject) => {
        child.once('error', reject);
        child.once('exit', () => reject(Error('native process exited before listening')));
        let output = '';
        child.stdout.on('data', data => {
          output += data;
          if (output.includes(`listening on 127.0.0.1:${app.port}`)) resolve();
        });
      });
      const timer = setTimeout(() => child.kill(), 30000);
      try { await ready; } finally { clearTimeout(timer); }
      app.listen = now() - t;
      await health(app.port, `127.0.0.1:${app.port}`, app.branch, app.port, app.db);
      app.healthy = now() - t;
    });
    row.start = now() - t;
    milestones(row, apps);
    row.health = Math.max(...apps.map(app => app.healthy - app.listen));
  } finally {
    t = now();
    await phase(apps, 5, async app => {
      if (!app.child) return;
      app.child.kill();
      await app.closed;
      if (app.child.pid) assert(!alive(app.child.pid));
    });
    row.down = now() - t;
    t = now();
    for (const app of apps) fs.unlinkSync(app.db);
    await phase(apps, 5, app => bind(app.port));
    assert.equal(hash(), seed);
    row.verify = now() - t;
  }
  return row;
}

function milestones(row, apps) {
  for (const key of ['spawn', 'listen', 'healthy']) {
    const values = apps.map(a => a[key]);
    assert(values.every(Number.isFinite));
    row[key] = values;
    row[`${key}First`] = Math.min(...values);
    row[`${key}Last`] = Math.max(...values);
  }
}

function identity(app, wt, origin, db, profile, smtp, proxy) {
  same(wt.worktree_path, app.dir);
  same(wt.main_repo_path, main);
  assert.equal(wt.branch, app.branch);
  assert.match(wt.slug, /^[a-z0-9-]+$/);
  same(db, path.join(app.dir, '.arboveil', 'db', `${wt.slug}.sqlite`));
  same(profile, path.join(app.dir, '.arboveil', 'browser-profile'));
  assert.equal(origin, `http://${wt.slug}.shop.localhost:${proxy}`);
  assert(Number.isInteger(smtp) && smtp > 0);
  const lease = { origin, db, profile, smtp, slug: wt.slug };
  if (app.lease) assert.deepEqual(lease, app.lease);
  else app.lease = lease;
}

function service(app, services, recovering = false) {
  assert.equal(services.length, 1);
  const { name, pid, port, started_at } = services[0];
  assert(name === 'api' && Number.isInteger(port) && port > 0);
  if (recovering && services[0].status === 'exited') assert(!alive(pid));
  else assert(services[0].status === 'running' && alive(pid));
  const current = { pid, port, started_at };
  if (app.service) assert.deepEqual(current, app.service);
  else app.service = current;
}

async function managed(items, bin, width, proxy, seed) {
  const apps = items.map(item => ({ ...item }));
  const row = { width };
  let daemon;
  async function av(cwd, ...args) {
    const { stdout } = await run(bin, ['--cwd', cwd, ...args, '--json'], { cwd, env, windowsHide: true, timeout: 45000 });
    const out = JSON.parse(stdout);
    assert(out.ok && !out.bypassed);
    return out;
  }
  async function status(app, running) {
    const s = await av(app.dir, 'status');
    assert(s.daemon_pid === daemon.pid && s.proxy_port === proxy);
    identity(app, s.worktree, s.origin, s.database.path, s.browser_profile_dir, s.smtp_port, proxy);
    if (running) service(app, s.services, app.recovering);
    else assert(!s.services?.length);
  }
  async function rollback(active, parallelism) {
    const total = now();
    async function stage(name, fn) {
      const start = now();
      await phase(active, parallelism, fn);
      row[name] = now() - start;
    }
    await stage('git', async ({ dir, branch }) => {
      same(await git(dir, 'rev-parse', '--show-toplevel'), dir);
      assert.equal(await git(dir, 'branch', '--show-current'), branch);
    });
    await stage('status', app => status(app, app.running));
    await stage('down', async app => {
      if (!app.running) return;
      const { pid } = app.service;
      if (!app.recovering) assert(alive(pid));
      const t = now();
      const [stop, exit] = await Promise.allSettled([av(app.dir, 'down'), exitTime(pid)]);
      if (stop.status === 'rejected') throw stop.reason;
      if (exit.status === 'rejected') throw exit.reason;
      assert(stop.value.stopped && !stop.value.note);
      same(stop.value.worktree, app.dir);
      app.exit = exit.value - t;
    });
    row.exits = active.map(app => app.exit);
    row.slowestExit = Math.max(...row.exits);
    await stage('lease', app => status(app, false));
    await stage('clean', async app => {
      same((await av(app.dir, 'clean')).worktree, app.dir);
      assert(!fs.existsSync(app.lease.db));
    });
    let t = now();
    const fleet = await av(main, 'ls', '--all');
    assert(fleet.count === 0 && !fleet.worktrees?.length);
    row.empty = now() - t;
    t = now();
    const stop = await av(main, 'daemon', 'stop');
    assert(stop.stopped && !stop.note);
    await exitTime(daemon.pid);
    row.shutdown = now() - t;
    t = now();
    const ports = [proxy];
    for (const app of apps) {
      if (app.service) {
        assert(!alive(app.service.pid));
        ports.push(app.service.port);
      }
      if (app.lease) {
        assert(!fs.existsSync(app.lease.db));
        ports.push(app.lease.smtp);
      }
    }
    await phase(ports, 5, bind);
    assert.equal(hash(), seed);
    row.verify = now() - t;
    row.rollback = now() - total;
  }

  try {
    let t = now();
    daemon = await av(main, 'daemon', 'start');
    row.boot = now() - t;
    assert(daemon.proxy_port === proxy && alive(daemon.pid));
    const wall = Date.now();
    t = now();
    await phase(apps, 5, async app => {
      const up = await av(app.dir, 'up');
      app.end = now() - t;
      identity(app, up.worktree, up.origin, up.database.db_path, up.browser_profile_dir, up.smtp_port, proxy);
      service(app, up.services);
      assert(!up.reused && fs.existsSync(app.lease.db));
      app.running = true;
      app.spawn = Date.parse(app.service.started_at) - wall;
      app.hydrate = up.hydrate_ms;
    });
    row.up = now() - t;
    await phase(apps, 5, async app => {
      const { origin, slug, db } = app.lease;
      await health(proxy, new URL(origin).host, slug, app.service.port, db);
      app.healthy = now() - t;
    });
    row.start = now() - t;
    row.health = row.start - row.up;
    row.hydrate = apps.map(a => a.hydrate);
    row.upEnds = apps.map(a => a.end);
    for (const values of [apps.map(a => a.service.pid), apps.flatMap(a => [a.service.port, a.lease.smtp]),
      apps.map(a => a.lease.origin), apps.map(a => a.lease.profile), apps.map(a => a.lease.db)]) {
      assert.equal(new Set(values).size, values.length);
    }
    await phase(apps, 5, async app => {
      const { lines } = await av(app.dir, 'logs');
      const marker = `[${app.lease.slug}] listening on 127.0.0.1:${app.service.port}`;
      const entry = lines.findLast(l => l.line.includes(marker));
      assert(entry && Date.parse(entry.timestamp) >= wall);
      app.listen = Date.parse(entry.timestamp) - wall;
    });
    milestones(row, apps);
    t = now();
    await phase(apps, 5, async app => {
      const warm = await av(app.dir, 'up');
      assert(warm.reused);
      identity(app, warm.worktree, warm.origin, warm.database.db_path, warm.browser_profile_dir, warm.smtp_port, proxy);
      service(app, warm.services);
    });
    row.reuse = now() - t;
    await rollback(apps, width);
    return row;
  } catch (error) {
    // A failed CLI may already have created a lease. Reconcile the private fleet,
    // including lost replies, without trusting a branch label or replaying clean.
    try {
      const state = await av(main, 'daemon', 'status');
      assert(state.running && state.health.proxy_port === proxy);
      if (daemon) assert.equal(state.health.pid, daemon.pid);
      daemon = state.health;
      const fleet = await av(main, 'ls', '--all');
      const active = [];
      for (const w of fleet.worktrees ?? []) {
        const app = apps.find(a => a.branch === w.branch);
        assert(app && !active.includes(app));
        identity(app, w, w.origin, w.db_path, w.browser_profile_dir, w.smtp_port, proxy);
        app.running = Boolean(w.services?.length);
        app.recovering = true;
        if (app.running) service(app, w.services, true);
        active.push(app);
      }
      assert.equal(active.length, fleet.count);
      await rollback(active, 1);
      emit({ recoveredLeases: active.length, verified: true });
    } catch (recovery) {
      retain = true;
      throw new AggregateError([error, recovery], `Cannot verify rollback; retained ${root}`, { cause: recovery });
    }
    throw error;
  }
}

const samples = new Map();
function record(round, size, mode, row) {
  emit({ round, size, mode, ...row });
  const key = `${mode}/${size}/${row.width ?? '-'}`;
  if (!samples.has(key)) samples.set(key, []);
  samples.get(key).push(row);
}

function summarize(rows) {
  const stats = {};
  for (const key of Object.keys(rows[0])) {
    if (key === 'width' || typeof rows[0][key] !== 'number') continue;
    const values = rows.map(r => r[key]).sort((a, b) => a - b);
    const n = values.length;
    stats[key] = { median: (values[Math.floor((n - 1) / 2)] + values[Math.floor(n / 2)]) / 2,
      p95: values[Math.ceil(n * 0.95) - 1], max: values.at(-1) };
  }
  return stats;
}

try {
  const t = now();
  const proxy = await bind(0);
  const seed = await setup(proxy);
  emit({ fixtureSetup: now() - t, node: process.version, windows: os.release(), rounds: +rounds });
  for (let round = 0; round < +rounds; round++) {
    for (const size of [5, 1]) {
      const items = shops.slice(0, size);
      const width = size === 1 ? 1 : [1, 5, 5, 1][round % 4];
      const order = binaries.map((_, i) => i);
      if (round % 2) order.reverse();
      assert(!interrupted, 'Benchmark interrupted');
      if (round % 2 === 0) record(round, size, 'native', await native(items, seed));
      for (const i of order) {
        assert(!interrupted, 'Benchmark interrupted');
        env.ARBOVEIL_HOME = path.join(root, `state-${i}`);
        record(round, size, i ? 'candidate' : 'baseline', await managed(items, binaries[i], width, proxy, seed));
      }
      assert(!interrupted, 'Benchmark interrupted');
      if (round % 2) record(round, size, 'native', await native(items, seed));
    }
  }
} finally {
  if (!retain) {
    const t = now();
    fs.rmSync(root, { recursive: true, maxRetries: 3 });
    assert(!fs.existsSync(root));
    emit({ fixtureRemoval: now() - t });
  }
}
for (const [group, rows] of samples) emit({ group, n: rows.length, ms: summarize(rows) });
