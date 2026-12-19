import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { installers } from './generate.mjs';

// Direct distribution must pin both downloads, including in offline documentation previews.
test('commands pin the shipped script and reject swapped release digests', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'install-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const sums = readFileSync('SHA256SUMS', 'utf8').trim().split(/\r?\n/);
  const archives = new Map(sums.map(line => line.split('  ').reverse()));
  const commands = installers(dir, 'v0.2.0', archives);
  for (const [key, ext] of [['shell', 'sh'], ['powershell', 'ps1']]) {
    const path = `install/v0.2.0/install.${ext}`;
    const digest = createHash('sha256').update(readFileSync(join(dir, path))).digest('hex');
    assert.equal(commands[key].url, `https://niks0501.github.io/arboveil/${path}`);
    assert.equal(commands[key].hash, digest);
    assert.equal(commands[key].update, commands[key].install);
    assert.notEqual(commands[key].uninstall, commands[key].install);
  }
  const [a, b] = archives.keys();
  const swapped = new Map(archives).set(a, archives.get(b)).set(b, archives.get(a));
  assert.throws(() => installers(dir, 'v0.2.0', swapped), /review archive checksums/);
});
