import { load } from 'cheerio';
import { globSync, existsSync, readFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { pins } from './catalog/index.mjs';
export function checkSite(coverage) {
  const pages = new Map(),
    links = [];
  for (const file of globSync('dist/**/*.html')) {
    const $ = load(readFileSync(file, 'utf8')),
      ids = $('[id]')
        .map((_, e) => e.attribs.id)
        .get();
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
      assert(link.startsWith('https://github.com/niks0501/arboveil/'), link);
      continue;
    }
    assert(url.pathname.startsWith('/arboveil/'), link);
    const dest = 'dist/' + url.pathname.slice(10) + (url.pathname.endsWith('/') ? 'index.html' : '');
    assert(existsSync(dest), `${file} -> ${dest}`);
    if (url.hash) assert(pages.get(dest)?.has(decodeURIComponent(url.hash.slice(1))), `${file} -> ${link}`);
  }
  for (const r of coverage.releases)
    for (const prefix of ['', coverage.latestStable + '/']) {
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
