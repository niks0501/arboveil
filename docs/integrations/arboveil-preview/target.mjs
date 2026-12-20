import { execFileSync } from 'node:child_process';
import { realpathSync } from 'node:fs';
import { isAbsolute, resolve } from 'node:path';

function read(program, ...args) {
  return execFileSync(program, args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] });
}

export function target(assigned) {
  const root = realpathSync.native('.');
  if (!assigned || !isAbsolute(assigned) || realpathSync.native(assigned) !== root ||
      resolve(import.meta.dirname, '..') !== root) {
    throw new Error('Run from the assigned checkout root');
  }
  const top = read('git', 'rev-parse', '--show-toplevel').trimEnd();
  const entries = read('git', 'worktree', 'list', '--porcelain', '-z').split('\0\0');
  if (realpathSync.native(top) !== root ||
      !entries.slice(1).some(entry => entry.startsWith(`worktree ${top}\0`))) {
    throw new Error('Expected a linked Git checkout');
  }

  const query = (...args) => JSON.parse(read('arboveil', '--cwd', root, ...args, '--json'));
  const bypass = query('bypass', 'status');
  if (bypass.ok !== true || bypass.bypassed !== false) throw new Error('Check Arboveil bypass');
  return runningPreview(root, query('status'), 'web');
}

export function runningPreview(root, status, service) {
  const { worktree, project, proxy_port: port, origin } = status;
  if (status.ok !== true || ('bypassed' in status && status.bypassed !== false) ||
      worktree?.is_main !== false || worktree.worktree_path !== root) {
    throw new Error('Status does not match the assigned linked checkout');
  }
  const label = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;
  if (![worktree.slug, project].every(s => typeof s === 'string' && label.test(s)) ||
      !Number.isInteger(port) || port < 1 || port > 65535 ||
      origin !== `http://${worktree.slug}.${project}.localhost:${port}`) {
    throw new Error('Invalid local preview origin');
  }
  // A service hostname is not the worktree origin. Verify who owns the root route.
  const routes = status.services?.filter(s => s.route === '/');
  const web = routes?.[0];
  if (status.preview_state !== 'running' || routes?.length !== 1 || web.name !== service ||
      web.status !== 'running' || web.origin !== `http://${service}.${worktree.slug}.${project}.localhost:${port}` ||
      !Number.isInteger(web.pid) || web.pid < 1 || !Number.isFinite(Date.parse(web.started_at))) {
    throw new Error(`Expected ${service} running at /`);
  }
  return { root, origin, pid: web.pid, started: web.started_at };
}

export function verifiedOrigin(current, snapshot, injected) {
  if (JSON.stringify(current) !== snapshot || injected !== current.origin) {
    throw new Error('Preview process or injected origin changed');
  }
  return injected;
}
