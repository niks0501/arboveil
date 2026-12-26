import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fixesEntry } from '../src/fixes.mjs';

export function githubLinks(coverage, guides) {
  const valid = new Set();
  for (const { version, previous, sha, commits, pulls } of coverage.releases) {
    valid.add(`tree/${version}`);
    valid.add(`releases/tag/${version}`);
    valid.add(previous ? `compare/${previous}...${version}` : `commits/${version}/`);
    for (const c of commits) valid.add(`commit/${c.sha}`);
    for (const p of pulls) valid.add(`pull/${p.number}`);
    const paths = execFileSync('git', ['ls-tree', '-rtz', '--full-tree', '--name-only', sha], {
      encoding: 'utf8',
    });
    for (const file of paths.split('\0').filter(Boolean)) {
      valid.add(`blob/${sha}/${file}`);
      valid.add(`tree/${sha}/${file}`);
    }
  }
  for (const [version, guide] of Object.entries(guides)) {
    const downloads = 'releases/download/' + version + '/';
    valid.add(downloads + 'SHA256SUMS');
    for (const archive of guide.downloads) valid.add(downloads + archive.name);
  }
  return valid;
}

export function warnings($, file, { limits, reviews, fixes, releases, stable: latest }) {
  const stable = $('body').attr('data-version') ?? latest;
  const slug = (value) =>
    value
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-|-$/g, '');
  const root = file.startsWith(`dist/${stable}/`) ? `/arboveil/${stable}/docs/` : '/arboveil/docs/';
  const linked = (row, target, label) =>
    assert(
      row
        .find('a')
        .toArray()
        .some((a) => a.attribs.href === target),
      `${file}: missing ${label} → ${target}`,
    );
  if (file.endsWith('/docs/limits/index.html')) {
    for (const l of limits) {
      const article = $(`[id="${l.id}"]`);
      assert(article.text().includes(l.impact), `Missing impact: ${l.id}`);
      if (l.fixed) {
        const fix = fixes.find((f) => f.key === l.key);
        const entry = releases
          .find((r) => r.version === fix.version)
          .entries.find((e) => fixesEntry(fix, e));
        assert(entry, `Missing fix: ${l.id}`);
        linked(article, `${root}whats-new/${fix.version}/#${fix.version}-${entry.id}`, l.id);
      }
    }
  }
  for (const warning of limits) {
    const prefix = root.replace('/arboveil/', 'dist/');
    if (warning.version === stable && warning.guides.some((g) => file === `${prefix}${g}index.html`)) {
      linked($('main'), `${root}limits/#${warning.id}`, warning.key);
    }
    if (
      file === `${prefix}whats-new/index.html` ||
      file === `${prefix}whats-new/${warning.version}/index.html`
    ) {
      linked($(`[data-release="${warning.version}"]`), `${root}limits/#${warning.id}`, warning.key);
    }
  }
  const kind = file.endsWith('/docs/reference/index.html')
    ? 'command'
    : file.endsWith('/docs/reference/config/index.html')
      ? 'setting'
      : null;
  if (!kind) return;
  for (const review of reviews.filter((r) => r.version === stable && r.kind === kind)) {
    const section = $(`#${slug(review.name)}`).closest('section');
    for (const key of review.keys) {
      const warning = limits.find((l) => l.version === stable && l.key === key);
      linked(section, `${root}limits/#${warning.id}`, review.name);
    }
  }
}
