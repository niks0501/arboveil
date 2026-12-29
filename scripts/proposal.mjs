import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { pending } from '../site/history/pending.mjs';
import { verifyContent, verifyFeeds } from '../site/automation/content.mjs';

const env = { ...process.env, GIT_NO_LAZY_FETCH: '1', GIT_OPTIONAL_LOCKS: '0' };
const git = (...args) => execFileSync('git', ['--no-replace-objects', ...args], {
  env, maxBuffer: 32 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe'],
});
const text = (...args) => git(...args).toString().trimEnd();
const resolve = ref => text('rev-parse', '--verify', ref);

function comparison() {
  const explicit = env.ARBOVEIL_CHECK_BASE;
  const refs = text('for-each-ref', '--format=%(refname)', 'refs/remotes/origin/main', 'refs/heads/main').split('\n');
  const target = explicit && explicit !== 'HEAD' ? explicit :
    ['refs/remotes/origin/main', 'refs/heads/main'].find(ref => refs.includes(ref));
  const hint = 'Need main history or set ARBOVEIL_CHECK_BASE to a full comparison commit SHA';
  assert(target, hint);
  try {
    const base = text('merge-base', '--all', target, 'HEAD');
    assert.match(base, /^[a-f0-9]{40}$/);
    return resolve(`${base}^{tree}`);
  } catch (error) {
    throw new Error(`No unique merge base with ${target}. ${hint}`, { cause: error });
  }
}

function check(base, tree, label) {
  if (tree === base) return;
  try {
    pending(base, tree, git);
    const bytes = path => git('cat-file', 'blob', `${tree}:${path}`);
    const review = JSON.parse(bytes('site/automation/review.json'));
    const releases = Object.entries(review.releases).map(([version, lock]) => ({ version, sha: lock.sha }));
    verifyContent(releases, review, resolve(`${tree}:site/src`), path => resolve(`${tree}:site/${path}`));
    verifyFeeds(review, {
      scoop: bytes('docs/packaging/scoop/arboveil.json'),
      homebrew: bytes('docs/packaging/homebrew/arboveil.rb'),
    });
  } catch (error) {
    throw new Error(`${label}: ${error.message}`, { cause: error });
  }
}

function verify() {
  const base = comparison();
  const head = resolve('HEAD^{tree}');
  if (!git('status', '--porcelain', '-z').length) return check(base, head, 'Branch');

  // Git must apply checkout filters, modes and ignores exactly as it would for
  // a commit. Keep even untracked blobs out of the real object store and index.
  const temp = mkdtempSync(join(tmpdir(), 'arboveil-proposal-'));
  try {
    const index = text('rev-parse', '--git-path', 'index');
    const objects = text('rev-parse', '--path-format=absolute', '--git-path', 'objects');
    env.GIT_INDEX_FILE = join(temp, 'index');
    env.GIT_OBJECT_DIRECTORY = join(temp, 'objects');
    env.GIT_ALTERNATE_OBJECT_DIRECTORIES = [objects, env.GIT_ALTERNATE_OBJECT_DIRECTORIES].filter(Boolean).join(delimiter);
    mkdirSync(env.GIT_OBJECT_DIRECTORY);
    copyFileSync(index, env.GIT_INDEX_FILE);
    const staged = text('write-tree');
    git('add', '-A', '--', '.');
    const working = text('write-tree');
    if (staged !== head && staged !== working) check(base, staged, 'Staged proposal');
    check(base, working, 'Working proposal');
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}

try {
  verify();
} catch (error) {
  console.error(error.message);
  process.exitCode = 2;
}
