import { spawnSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { target } from './target.mjs';

const [, , assigned, heading] = process.argv;
if (!heading?.trim()) throw new Error('Supply the expected branch heading');
const preview = target(assigned);
const cli = createRequire(import.meta.url).resolve('@playwright/test/cli');
const child = spawnSync('arboveil', [
  '--cwd', preview.root, 'exec', '--', process.execPath, cli,
  'test', '--config', 'arboveil-preview/preview.config.mjs',
], {
  stdio: 'inherit',
  env: { ...process.env, PREVIEW_TARGET: JSON.stringify(preview), PREVIEW_HEADING: heading },
});
if (child.error) throw child.error;
process.exitCode = child.status ?? 1;
