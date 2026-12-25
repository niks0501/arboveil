// DESIGN.md, Typography: "Names of commands, settings, flags and files are monospace", and a flag
// never breaks across lines. The strings are taken from the reviewed editions.
import assert from 'node:assert/strict';
import test from 'node:test';
import { mono, flags } from '../src/names.mjs';

test('names in reviewed sentences become code, without their backticks', () => {
  assert.equal(
    mono('Set database.mode in arboveil.toml, then run arboveil wt rm with --force.'),
    'Set <code>database.mode</code> in <code>arboveil.toml</code>, then run <code>arboveil wt rm</code> with <code><span class="flag">--force</span></code>.',
  );
  assert.equal(
    mono('LIVE_KEY_BLOCKED keeps `preview_state` and PORT.'),
    '<code>LIVE_KEY_BLOCKED</code> keeps <code>preview_state</code> and <code>PORT</code>.',
  );
});

test('a whole command in a sentence is one piece of code', () => {
  assert.equal(
    mono('Run arboveil --version, then npm update -g @niks0501/arboveil.'),
    'Run <code>arboveil <span class="flag">--version</span></code>, then <code>npm update <span class="flag">-g</span> @niks0501/arboveil</code>.',
  );
});

test('ordinary words stay words', () => {
  const sentence = 'Arboveil works with Node.js, e.g. when the arboveil error is for one branch.';
  assert.equal(mono(sentence), sentence);
});

test('markup in reviewed text is shown, not run', () => {
  assert.equal(mono('arboveil exec -- <cmd> & "x"'), '<code>arboveil exec</code> -- &lt;cmd&gt; &amp; &quot;x&quot;');
});

test('each flag of a usage line holds together', () => {
  assert.equal(
    flags('--keep, -k <n>'),
    '<span class="flag">--keep</span>, <span class="flag">-k</span> &lt;n&gt;',
  );
});
