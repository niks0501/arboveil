import assert from 'node:assert/strict';
import test from 'node:test';
import { commands, globalFlags, settings, errorSchema, pins as catalogPins, delta } from '../catalog/index.mjs';
import { checkCatalog } from '../catalog/check.mjs';
import { releases } from '../history/index.mjs';
import { checkHistory } from '../history/check.mjs';
import { limits, pins, reviews, fixes, hostChecks, commitment } from '../limits/index.mjs';
import { validateLimits } from '../limits/check.mjs';

// The catalog and history README examples describe the original snapshots, not later editions.
test('a site consumer can select the stable guide and its matching catalog', () => {
  const { latestStable, releases: coverage } = checkHistory();
  const current = releases.find(r => r.version === latestStable);
  assert.ok(current, `missing release notes for ${latestStable}`);
  assert.equal(coverage.find(r => r.version === latestStable).sha, current.sha);

  const catalog = checkCatalog({ commands, globalFlags, settings, errorSchema, delta });
  assert.equal(catalog.to, current.version);
  assert.equal(catalog.from, current.previous);
  assert.equal(catalogPins[current.version], current.sha);
});

// The limits README example distinguishes current trace evidence from historical fixes.
test('a site consumer can link trace warnings to pinned sources and find resolved warnings', () => {
  validateLimits({ versions: [delta.from, delta.to] });
  const warnings = limits.filter(row => row.version === delta.to && row.commands.includes('trace'));
  const resolved = limits.filter(row => row.fixed === delta.to);
  const sources = warnings.flatMap(row => row.evidence.map(path => `${pins[row.version]}:${path}`));

  const trace = reviews.find(r => r.version === delta.to && r.kind === 'command' && r.name === 'trace');
  assert.deepEqual(new Set(warnings.map(row => row.key)), new Set(trace.keys));
  assert.ok(sources.includes(`${catalogPins[delta.to]}:internal/redact/redact.go`));
  assert.deepEqual(new Set(resolved.map(row => row.key)),
    new Set(fixes.filter(f => f.version === delta.to && !f.developmentOnly).map(f => f.key)));
  assert.ok(hostChecks.length > 0);
  assert.match(commitment, /\S/);
});
