import { githubLinks, warnings } from './automation/links.mjs';
import { createHash } from 'node:crypto';
import { load } from 'cheerio';
import { globSync, existsSync, readFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';

const t3Template = 'https://github.com/niks0501/arboveil/blob/main/docs/integrations/t3.json';
const previewFolder = 'https://github.com/niks0501/arboveil/tree/main/docs/integrations/arboveil-preview';
const agentPolicies = new Set([
  previewFolder,
  t3Template,
  'https://github.com/niks0501/arboveil/blob/v0.2.2/docs/integrations/t3.json',
  'https://code.claude.com/docs/en/legal-and-compliance',
  'https://code.claude.com/docs/en/hooks',
  'https://openai.com/policies/usage-policies/',
  'https://developers.openai.com/codex/hooks/',
  'https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/',
  'https://geminicli.com/docs/resources/tos-privacy/',
  'https://antigravity.google/terms/',
  'https://antigravity.google/docs/workspace-trust/',
]);

export function checkSite(coverage) {
  const data = JSON.parse(readFileSync('.generated/data.json'));
  const { pins, guides } = data;
  for (const guide of Object.values(guides)) {
    for (const { url, hash } of Object.values(guide.installers)) {
      const path = new URL(url).pathname.slice('/arboveil/'.length);
      assert.equal(createHash('sha256').update(readFileSync(`dist/${path}`)).digest('hex'), hash, path);
    }
  }
  // App Builders PH proves the maintainer's ownership by reading this tag from the published homepage.
  assert.equal(
    load(readFileSync('dist/index.html', 'utf8'))('head meta[name="appbuildersph-verification"]').attr('content'),
    'hfbolrs1dylxxrmatoanbc26ygmyszvv',
    'Homepage lost its App Builders PH verification tag',
  );
  const external = githubLinks(coverage, guides);
  const pages = new Map(),
    links = [];
  for (const file of globSync('dist/**/*.html')) {
    const $ = load(readFileSync(file, 'utf8')),
      ids = $('[id]')
        .map((_, e) => e.attribs.id)
        .get();
    const page = file.replaceAll(String.fromCharCode(92), '/');
    warnings($, page, data);
    if (page.endsWith('/docs/agents/index.html')) {
      // The copied launcher must take the host assignment, not infer it from the current directory.
      const preview = $('#playwright-test').nextUntil('h2');
      assert.equal(preview.find('a').first().attr('href'), previewFolder);
      assert.equal(
        preview.filter('pre[data-copy="Playwright preview"]').text(),
        'node arboveil-preview/run.mjs "$HOST_ROOT" "billing"',
        `${page}: Playwright preview`,
      );

      // Orca's Project shortcuts must copy one terminal command each, never a cleanup sequence.
      const recipe = $('#orca-quick-commands').nextUntil('h2', 'pre[data-copy]');
      assert.deepEqual(
        recipe.toArray().map((el) => [$(el).attr('data-copy'), $(el).text()]),
        [
          ['Orca Preview', 'arboveil up --json'],
          ['Orca Status', 'arboveil status --json'],
          ['Orca Stop', 'arboveil down --json'],
        ],
        `${page}: Orca Quick Commands`,
      );

      // T3 imports individual scripts. Extra fields could enable automatic startup or change thread defaults.
      const actions = [['Preview', 'up'], ['Status', 'status'], ['Stop', 'down']];
      const t3 = $('#t3-code-actions').nextUntil('h2');
      assert.equal(t3.find('a').first().attr('href'), t3Template);
      const template = JSON.parse(readFileSync('../docs/integrations/t3.json'));
      assert.deepEqual(template, {
        scripts: actions.map(([name, verb]) => ({
          name, command: `arboveil --linked-only --expect-env T3CODE_WORKTREE_PATH ${verb} --json`,
        })),
      });
      const guard = String.raw`$env:T3CODE_WORKTREE_PATH -and $PWD.Path -ceq $env:T3CODE_WORKTREE_PATH -and (git rev-parse --show-toplevel) -ceq $PWD.Path.Replace('\','/') -and (Test-Path -LiteralPath (git rev-parse --git-path commondir) -PathType Leaf)`;
      assert.deepEqual(
        t3.filter('pre[data-copy]').toArray().map((el) => [$(el).attr('data-copy'), $(el).text()]),
        actions.map(([name, verb]) => [
          `T3 PowerShell ${name}`,
          `if (${guard}) { arboveil --cwd "$env:T3CODE_WORKTREE_PATH" ${verb} --json } else { throw 'Expected linked worktree root' }`,
        ]),
        `${page}: T3 Code actions`,
      );
    }
    if (page.endsWith('/docs/guides/index.html')) {
      const root = '/arboveil/' + page.slice(5, -'docs/guides/index.html'.length);
      const art = $('img:not(.mark),a.art')
        .map((_, el) => el.attribs.src ?? el.attribs.href)
        .get();
      assert.equal(new Set(art).size, 8, `${page}: expected four themed pairs`);
      for (const link of art)
        assert.equal(link, root + link.split('/').at(-1), `${page}: wrong edition for ${link}`);
    }
    assert.equal(new Set(ids).size, ids.length, `Duplicate anchor in ${file}`);
    pages.set(file.replaceAll(String.fromCharCode(92), '/'), new Set(ids));
    $('[href],[src]').each((_, el) => links.push([file, el.attribs.href ?? el.attribs.src]));
  }
  for (const [file, link] of links) {
    const url = new URL(
      link,
      'https://local/arboveil/' + file.slice(5).replaceAll(String.fromCharCode(92), '/'),
    );
    if (url.origin !== 'https://local') {
      if (file.replaceAll(String.fromCharCode(92), '/').endsWith('/docs/agents/index.html') && agentPolicies.has(link)) continue;
      const repo = 'https://github.com/niks0501/arboveil/';
      assert(link.startsWith(repo) && external.has(link.slice(repo.length)), file + ' -> ' + link);
      continue;
    }
    assert(url.pathname.startsWith('/arboveil/'), link);
    const dest = 'dist/' + url.pathname.slice(10) + (url.pathname.endsWith('/') ? 'index.html' : '');
    assert(existsSync(dest), `${file} -> ${dest}`);
    if (url.hash) assert(pages.get(dest)?.has(decodeURIComponent(url.hash.slice(1))), `${file} -> ${link}`);
  }
  for (const r of coverage.releases)
    for (const prefix of ['', ...Object.keys(guides).map((v) => v + '/')]) {
      const page = pages.get(`dist/${prefix}docs/whats-new/${r.version}/index.html`);
      for (const e of r.entries)
        for (const ids of [page, pages.get(`dist/${prefix}docs/whats-new/index.html`)])
          assert(ids?.has(`${r.version}-${e.id}`), e.id);
    }
  for (const path of globSync('dist/raw/*/*.json')) {
    const [, , tag, file] = path.replaceAll(String.fromCharCode(92), '/').split('/');
    assert(readFileSync(path).equals(execFileSync('git', ['show', `${pins[tag]}:docs/schemas/${file}`])));
  }
  assert(existsSync('dist/pagefind/pagefind.js'));
  console.log(`${pages.size} pages, ${links.length} references verified`);
}
