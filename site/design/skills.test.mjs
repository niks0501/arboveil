import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { marked } from 'marked';
import { parse } from 'yaml';

// The project design skill index governs discovery, not the CLI's onboarding skill
// or the nested subskills that ship inside the Taste distribution.
const skills = join(import.meta.dirname, '../../.agents/skills');
const read = (file) => readFileSync(join(skills, file), 'utf8').replaceAll('\r\n', '\n');
const tracked = (...args) =>
  execFileSync('git', ['ls-files', ...args], { cwd: skills, encoding: 'utf8' }).trimEnd();

test('the vendor index and top-level skill names agree', () => {
  const index = marked.lexer(read('README.md'))
    .find((t) => t.type === 'table' && t.header[0].text === 'Skill');
  assert(index?.rows.length, 'List project skills in the Skill column of .agents/skills/README.md');
  const names = index.rows.map(([cell]) => cell.tokens.map((token) => token.text).join(''));
  const files = tracked('--', ':(glob)*/SKILL.md').split('\n');
  assert.deepEqual(
    files,
    names.map((name) => `${name}/SKILL.md`).sort(),
    'Track one top-level SKILL.md per listed skill',
  );
  for (const file of files) {
    const front = read(file).match(/^---\n([\s\S]*?)\n---(?:\n|$)/);
    assert(front, `${file}: restore the YAML front matter`);
    const [directory] = file.split('/');
    assert.equal(parse(front[1])?.name, directory, `${file}: set name to ${directory}`);
  }
});

test('Git preserves the executable mode of the Impeccable launcher', () => {
  const launcher = 'impeccable/scripts/impeccable';
  assert.equal(
    tracked('--format=%(objectmode)', '--', launcher),
    '100755',
    `Run git update-index --chmod=+x .agents/skills/${launcher} from the repository root`,
  );
});
