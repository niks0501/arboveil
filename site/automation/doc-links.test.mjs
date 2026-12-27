import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { join, posix } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { load } from 'cheerio';
import GitHubSlugger from 'github-slugger';
import { marked } from 'marked';

const root = fileURLToPath(new URL('../../', import.meta.url));

// The guide v3 link in the release limits outlived its heading in the root README.
test('repository Markdown links resolve to tracked paths and existing headings', (t) => {
  const files = execFileSync('git', ['ls-files', '-z'], { cwd: root, encoding: 'utf8' })
    .split('\0').filter(Boolean);
  const paths = new Set(['.', ...files]);
  const anchors = new Map();
  const links = [];
  for (const file of files) {
    for (let dir = posix.dirname(file); !paths.has(dir); dir = posix.dirname(dir)) paths.add(dir);
    if (!file.endsWith('.md')) continue;
    const $ = load(marked.parse(readFileSync(join(root, file), 'utf8')));
    const slugger = new GitHubSlugger();
    const ids = new Set();
    $('h1,h2,h3,h4,h5,h6').each((_, h) => ids.add(slugger.slug($(h).text())));
    $('[id]').each((_, el) => ids.add(el.attribs.id));
    anchors.set(file, ids);
    $('a[href],img[src]').each((_, el) => {
      const href = el.attribs.href ?? el.attribs.src;
      if (!/^(?:[a-z][\w+.-]*:|\/\/)/i.test(href)) links.push({ file, href });
    });
  }

  let checked = 0;
  for (const { file, href } of links) {
    const [path, ...hash] = href.split('#');
    const fragment = decodeURIComponent(hash.join('#'));
    const name = decodeURIComponent(path.split('?')[0]);
    // Directory links in the Astro guides are generated routes, checked against the built site.
    if (file.startsWith('site/src/') && name.endsWith('/')) continue;
    const base = name.startsWith('/') ? '.' : posix.dirname(file);
    const target = name ? posix.join(base, name).replace(/\/$/, '') : file;
    assert(paths.has(target), `${file}: ${href} — link to a tracked file or directory instead of ${target}`);
    if (fragment && anchors.has(target)) {
      assert(
        anchors.get(target).has(fragment),
        `${file}: ${href} — replace #${fragment} with a heading in ${target} or link to the matching edition`,
      );
    }
    checked++;
  }
  assert(checked, 'Expected local links in the repository documentation');
  t.diagnostic(`Checked ${checked} local links across ${anchors.size} Markdown files`);
});
