import assert from 'node:assert/strict';
import test from 'node:test';
import { checkExamples } from './check.mjs';
import { examples, lab } from './index.mjs';

test('the release examples and independent lab runs cover the tagged contracts', () => {
  assert.deepEqual(checkExamples(), { schemas: 26, alternatives: 26, examples: 69, replays: 6 });
});

test('a bad nested field fails even when another valid example covers that schema', () => {
  const records = structuredClone(examples);
  records.find(row => row.schema === 'trace').output.traces[0].status = '200';
  assert.throws(() => checkExamples(records), /trace .*status must be integer/);
});

test('normal success does not cover a bypassed up response', () => {
  const records = examples.filter(row => row.schema !== 'up' || !row.output.bypassed);
  assert.throws(() => checkExamples(records), /Missing up oneOf/);
});

test('a missing shared error envelope fails coverage', () => {
  assert.throws(() => checkExamples(examples.filter(row => row.schema !== 'error')), /Missing example for error/);
});

test('a schema-valid mail capture must still belong to the selected worktree', () => {
  const runs = structuredClone(lab);
  const mail = runs.find(row => row.scene === 'mail');
  mail[mail.branch].inbox.messages[0].subject = `Welcome from ${mail[mail.peer].status.worktree.slug}`;
  assert.throws(() => checkExamples(examples, runs), /Welcome from/);
});
