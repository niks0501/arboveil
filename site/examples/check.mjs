import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import Ajv2020 from 'ajv/dist/2020.js';
import addFormats from 'ajv-formats';
import { examples, lab, release as baseline } from './index.mjs';

function git(...args) {
  return execFileSync('git', ['--no-replace-objects', ...args], { encoding: 'utf8' }).trim();
}

function readSchemas(release, pin) {
  const commit = pin ?? git('rev-parse', `refs/tags/${release.tag}^{commit}`);
  assert.equal(commit, release.commit, `Unexpected ${release.tag} commit`);
  const dir = `${commit}:docs/schemas`;
  const files = git('ls-tree', '--full-tree', '--name-only', dir).split(/\r?\n/).filter(file => file.endsWith('.schema.json'));
  assert.equal(files.length, 26, `Missing schemas for ${release.tag}`);
  return new Map(files.map(file => [
    file.slice(0, -'.schema.json'.length), JSON.parse(git('show', `${dir}/${file}`)),
  ]));
}

const scenes = {
  health: ['status', 'preview_state', '/health', 200],
  boom: ['trace', 'traces[0].stderr_lines', '/boom', 500],
  mail: ['inbox', 'messages[0].subject', '/send-mail', 200],
};

function checkLab(runs, validate) {
  const pairs = new Set();
  for (const run of runs) {
    const { branch, scene, peer, auth, billing } = run;
    assert.ok(['auth', 'billing'].includes(branch) && Object.hasOwn(scenes, scene));
    assert.equal(peer, branch === 'auth' ? 'billing' : 'auth');
    pairs.add(`${branch}/${scene}`);
    const [schema, field] = scenes[scene];
    assert.equal(run.schema, schema);
    assert.equal(run.field, field);
    assert.equal(run.command, `arboveil ${schema}${scene === 'boom' ? ' --errors' : ''} --json`);
    for (const side of [branch, peer]) {
      const { status, response, trace, inbox } = run[side];
      const action = side === branch ? scene : 'health';
      const [, , path, code] = scenes[action];
      validate('status', status);
      const { slug } = status.worktree;
      assert.equal(status.worktree.branch, side);
      assert.equal(status.origin, `http://${slug}.shop.localhost:1355`);
      assert.equal(status.preview_state, 'running');
      assert.equal(status.services[0].status, 'running');
      assert.equal(status.database.mode, 'sqlite-backup');
      assert.equal(status.inbox_unread, Number(action === 'mail'));
      assert.equal(status.recent_5xx.length, Number(action === 'boom'));
      assert.equal(response.path, path);
      assert.equal(response.status, code);
      assert.equal(response.body.ok, code === 200);
      if (action === 'health') {
        assert.equal(response.body.worktree, slug);
        assert.equal(response.body.port, status.services[0].port);
        assert.equal(response.body.db, status.database.path);
      }
      if (action === 'boom') {
        validate('trace', trace);
        assert.equal(trace.errors_only, true);
        assert.equal(trace.worktree, slug);
        assert.equal(trace.count, 1);
        assert.deepEqual(trace.traces, status.recent_5xx);
        const [error] = trace.traces;
        assert.equal(error.path, path);
        assert.equal(error.status, code);
        assert.deepEqual(JSON.parse(error.response_snippet), response.body);
        assert.match(error.stderr_lines.join('\n'), /ReferenceError: checkoutToken is not defined/);
      }
      if (scene === 'mail') {
        validate('inbox', inbox);
        assert.equal(inbox.worktree, slug);
        assert.equal(inbox.count, status.inbox_unread);
        assert.equal(inbox.messages.length, inbox.count);
        if (side === branch) {
          assert.equal(response.body.sent_to_port, status.smtp_port);
          assert.equal(inbox.messages[0].kind, 'email');
          assert.equal(inbox.messages[0].subject, `Welcome from ${slug}`);
        }
      }
    }
    assert.equal(auth.status.daemon_pid, billing.status.daemon_pid);
    assert.notEqual(auth.status.origin, billing.status.origin);
    assert.notEqual(auth.status.database.path, billing.status.database.path);
    assert.notEqual(auth.status.services[0].port, billing.status.services[0].port);
    assert.notEqual(auth.status.smtp_port, billing.status.smtp_port);
  }
  assert.equal(pairs.size, 6, 'Missing lab replay');
  assert.equal(runs.length, pairs.size, 'Duplicate lab replay');
}

export function checkExamples(records = examples, runs = lab, release = baseline, pin) {
  const schemas = readSchemas(release, pin);
  // The ls and logs schemas after v0.2.2 narrow shared properties inside oneOf branches.
  // That is valid draft 2020-12, which these two Ajv authoring lints refuse.
  const ajv = new Ajv2020({ strict: true, strictRequired: false, strictTypes: false, allErrors: true });
  addFormats(ajv);
  const validators = new Map();
  for (const [name, schema] of schemas) {
    assert.equal(schema.$schema, 'https://json-schema.org/draft/2020-12/schema');
    validators.set(name, ajv.compile(schema));
  }
  function validate(name, output, label = 'lab') {
    const check = validators.get(name);
    assert.ok(check, `Unknown schema: ${name}`);
    if (!check(output)) throw new Error(`${name} (${label}): ${ajv.errorsText(check.errors)}`);
  }
  const seen = new Set();
  for (const { schema, output, variant, command, exitCode } of records) {
    validate(schema, output, variant);
    assert.ok(variant && !seen.has(`${schema}/${variant}`), `Missing or duplicate variant: ${schema}/${variant}`);
    seen.add(`${schema}/${variant}`);
    assert.ok(Number.isInteger(exitCode) && exitCode >= 0, command);
    assert.equal(output.ok, exitCode === 0, command);
    if (schema === 'exec') assert.equal(output.exit_code, exitCode, command);
    if (schema === 'version') assert.equal(`v${output.version}`, release.tag);
    assert.ok(command.startsWith('arboveil ') && command.includes('--json'), command);
  }
  let alternatives = 0;
  for (const [name, schema] of schemas) {
    const outputs = records.filter(record => record.schema === name).map(record => record.output);
    assert.ok(outputs.length, `Missing example for ${name}`);
    // Resolve branches inside the compiled root so local $defs keep their original scope.
    for (const index of (schema.oneOf ?? []).keys()) {
      const branch = ajv.getSchema(`${schema.$id}#/oneOf/${index}`);
      assert.ok(outputs.some(output => branch(output)), `Missing ${name} oneOf[${index}]`);
      alternatives++;
    }
    if (name === 'skill') {
      for (const op of schema.properties.operation.enum) {
        assert.ok(outputs.some(output => output.operation === op && !output.dry_run), `Missing skill ${op}`);
      }
    }
    if (name === 'error') {
      for (const safe of [true, false]) {
        assert.ok(outputs.some(output => output.details?.fallback_safe === safe), `Missing fallback_safe: ${safe}`);
      }
    }
  }
  checkLab(runs, validate);
  return { schemas: schemas.size, alternatives, examples: records.length, replays: runs.length };
}

if (import.meta.main) console.log(checkExamples());
