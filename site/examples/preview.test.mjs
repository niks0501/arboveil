import assert from 'node:assert/strict';
import test from 'node:test';
import { lab } from './index.mjs';
import { runningPreview, verifiedOrigin } from '../../docs/integrations/arboveil-preview/target.mjs';

// The preview guide promises to reject a sibling even when both services are healthy.
test('Playwright accepts only the assigned running preview and its injected origin', () => {
  const { auth, billing } = lab.find(run => run.scene === 'health' && run.branch === 'auth');
  const { status } = auth;
  const root = status.worktree.worktree_path;
  const current = runningPreview(root, status, 'api');
  const snapshot = JSON.stringify(current);
  assert.equal(verifiedOrigin(current, snapshot, status.origin), status.origin);
  assert.throws(() => runningPreview(root, billing.status, 'api'), /assigned/);
  assert.throws(() => runningPreview(root, status, 'web'), /running/);
  assert.throws(() => runningPreview(root, { ...status, services: null }, 'api'), /running/);
  assert.throws(() => runningPreview(root, { ...status, origin: billing.status.origin }, 'api'), /origin/);
  assert.throws(() => verifiedOrigin(current, snapshot, billing.status.origin), /origin/);
  assert.throws(() => verifiedOrigin(current, snapshot, undefined), /origin/);
  const other = runningPreview(billing.status.worktree.worktree_path, billing.status, 'api');
  assert.throws(() => verifiedOrigin(other, snapshot, other.origin), /changed/);
});
