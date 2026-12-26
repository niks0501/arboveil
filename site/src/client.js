import home from './home.js';
import { mono } from './names.mjs';
const one = (selector) => document.querySelector(selector);
const all = (selector) => [...document.querySelectorAll(selector)];
const { root, docs } = document.body.dataset;
const html = document.documentElement;
const menu = one('#menu');
const header = one('header');
function setMenu(open) {
  menu.setAttribute('aria-expanded', String(open));
  if (header) header.dataset.menuOpen = String(open);
}
if (menu) {
  setMenu(false);
  menu.onclick = () => setMenu(menu.getAttribute('aria-expanded') !== 'true');
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && menu.getAttribute('aria-expanded') === 'true') {
      setMenu(false);
      menu.focus();
    }
  });
}
document.addEventListener('keydown', (e) => {
  if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey || e.target.closest('input,textarea,select')) return;
  e.preventDefault();
  const field = one('#search')?.elements.q;
  if (field) field.focus();
  else location.assign(docs + 'search/#q');
});
const theme = one('#theme');
function themeLabel() {
  theme.dataset.next = getComputedStyle(html).colorScheme === 'dark' ? 'light' : 'dark';
  theme.setAttribute('aria-label', `Use ${theme.dataset.next} theme`);
  theme.querySelector('.theme-word').textContent = `Use ${theme.dataset.next} theme`;
}
themeLabel();
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', themeLabel);
theme.onclick = () => {
  html.dataset.theme = theme.dataset.next;
  try {
    localStorage.setItem('theme', html.dataset.theme);
  } catch {}
  themeLabel();
};
for (const link of all('[data-edition]'))
  link.onclick = () => {
    if (!link.pathname.endsWith("/reference/json/")) link.hash = location.hash;
    link.search = location.search;
  };
for (const heading of all('main h2[id],main h3[id]')) {
  const link = document.createElement('a');
  link.href = '#' + heading.id;
  // Copies the heading's own markup so monospace names stay monospace, without nesting its links.
  for (const node of heading.childNodes)
    link.append(...(node.nodeName === 'A' ? [...node.childNodes] : [node]).map((n) => n.cloneNode(true)));
  if (heading.tagName === 'H2' && !heading.closest('[data-filter]')) one('.toc nav')?.append(link);
  if (!heading.querySelector('a')) {
    const anchor = link.cloneNode(true);
    anchor.className = 'permalink';
    heading.replaceChildren(anchor);
  }
}
for (const pre of all('[data-copy]')) {
  const button = document.createElement('button');
  button.textContent = 'Copy';
  const icon = one('#copy-icon');
  if (icon) button.prepend(icon.content.cloneNode(true));
  button.className = 'copy';
  const label = pre.dataset.copy;
  if (label) button.setAttribute('aria-label', 'Copy ' + label);
  const status = document.createElement('span');
  status.setAttribute('role', 'status');
  button.onclick = async () => {
    status.textContent = '';
    try {
      await navigator.clipboard.writeText(pre.textContent);
      status.textContent = 'Copied';
    } catch {
      status.textContent = 'Select and copy manually';
      window.getSelection()?.selectAllChildren(pre);
    }
  };
  const box = document.createElement('div');
  box.className = 'cmd-box';
  pre.before(box);
  box.append(button, pre, status);
}
if (one('#lab')) home();
if (one('#filters')) {
  const inputs = all('#filters input,#filters select');
  function filter() {
    let count = 0;
    const term = inputs.find((i) => i.name === 'text')?.value.trim().toLowerCase() ?? '';
    for (const section of all('[data-release]')) section.hidden = false;
    for (const el of all('[data-filter]')) {
      const data = {
        version: el.closest('[data-release]')?.dataset.release,
        category: el.dataset.filter,
        ...el.dataset,
      };
      el.hidden = !inputs.every(
        ({ name, value }) =>
          !value ||
          (name === 'text' ? `${el.textContent} ${data.category}`.toLowerCase().includes(term) : data[name] === value),
      );
      if (!el.hidden) count++;
      revealMatch(el, term);
    }
    for (const group of all('[data-group]'))
      group.hidden = !group.querySelector('[data-filter]:not([hidden])');
    for (const section of all('[data-release]'))
      section.hidden = !section.querySelector('[data-filter]:not([hidden])');
    one('#count').textContent = count
      ? count === 1
        ? '1 match'
        : `${count} matches`
      : 'No matches. Reset filters to see everything.';
  }
  // Opens a folded entry when the search text is only inside it, and folds it again afterwards. A fold
  // the reader or a link opened is left alone.
  function revealMatch(entry, term) {
    const more = entry.querySelector('.entry-more');
    if (!more) return;
    const text = (parent, skip) =>
      [...parent.children]
        .filter((child) => child !== skip)
        .map((child) => child.textContent)
        .join(' ')
        .toLowerCase();
    const wanted =
      !!term &&
      !entry.hidden &&
      !text(entry, more).includes(term) &&
      text(more, more.querySelector('summary')).includes(term);
    if (wanted && !more.open) {
      more.open = true;
      more.dataset.matched = '';
    } else if (!wanted && 'matched' in more.dataset) {
      more.open = false;
      delete more.dataset.matched;
    }
  }
  function reset() {
    inputs.forEach((i) => (i.value = ''));
    filter();
  }
  one('#filters button').onclick = reset;
  inputs.forEach((i) => (i.oninput = filter));
  window.addEventListener('hashchange', () => {
    reset();
    document.getElementById(location.hash.slice(1))?.scrollIntoView();
  });
  filter();
}
// The entry holding more of the searched words than any other, or than the release's introduction.
function matchedEntry({ anchors, content, locations }, query) {
  const words = content.split(/\s+/);
  const found = (from, to) =>
    new Set(locations.filter((l) => l >= from && l < to).map((l) => words[l].toLowerCase().replace(/\W/g, '')))
      .size;
  const entries = anchors.filter((a) => a.element === 'article');
  // The last entry's range runs on to the end of the page, so counting words alone can favour it
  // over an entry that quotes the whole query.
  const phrase = query.toLowerCase().split(/\s+/).join(' ');
  const quoted = phrase.includes(' ') && entries.find((entry, i) =>
    words.slice(entry.location, entries[i + 1]?.location).join(' ').toLowerCase().includes(phrase));
  if (quoted) return quoted.id;
  let best,
    most = found(0, entries[0]?.location ?? Infinity);
  entries.forEach((entry, i) => {
    const count = found(entry.location, entries[i + 1]?.location ?? Infinity);
    if (count > most) [best, most] = [entry.id, count];
  });
  return best;
}
if (one('#search')) {
  const form = one('#search'),
    q = form.elements.q,
    feedback = one('#feedback'),
    results = one('#results');
  let request = 0;
  async function search() {
    const id = ++request;
    results.replaceChildren();
    feedback.textContent = 'Searching…';
    try {
      const engine = await import(/* @vite-ignore */ '/arboveil/pagefind/pagefind.js');
      const response = await engine.search(q.value.trim().replace(/^--/, ''), {
        filters: { edition: document.body.dataset.version },
      });
      const hits = await Promise.all(response.results.slice(0, 30).map((hit) => hit.data()));
      if (id !== request) return;
      const flag = q.value.trim();
      for (const link of all('[hidden] [data-flag]')) {
        if (link.dataset.flag === flag) results.append(link.cloneNode(true), document.createElement('hr'));
      }
      feedback.textContent = hits.length
        ? `Showing ${hits.length} of ${response.results.length} results`
        : 'No results. Try a shorter term or browse by topic.';
      for (const hit of hits) {
        const a = document.createElement('a');
        const url = new URL(hit.sub_results?.[0]?.url || hit.url, location.href);
        // Pagefind stops at headings. A release note hit goes on to the entry that holds the match.
        if (url.pathname.includes('/docs/whats-new/')) {
          const id = matchedEntry(hit, q.value.trim());
          if (id) url.hash = id;
        }
        const path = url.pathname.replace(/^\/arboveil\//, '').replace(/^v[0-9][^/]*\//, '');
        a.href = root + path.replace(/index\.html$/, '') + url.hash;
        a.innerHTML = mono(hit.meta.title);
        const p = document.createElement('p');
        // Pagefind escapes its excerpt; read it as text before marking names.
        p.innerHTML = mono(new DOMParser().parseFromString(hit.excerpt, 'text/html').body.textContent);
        results.append(a, p);
      }
    } catch {
      if (id === request) feedback.textContent = 'Search is unavailable. Browse the topics below.';
    }
  }
  form.onsubmit = (e) => {
    e.preventDefault();
    history.replaceState(null, '', docs + 'search/?q=' + encodeURIComponent(q.value));
    search();
  };
  q.value = new URLSearchParams(location.search).get('q') || '';
  if (q.value) search();
}
const topicsDrawer = one('.topics-drawer');
if (topicsDrawer) {
  // Keep topics folded behind the native summary on narrow screens while keeping desktop open.
  const mq = matchMedia('(max-width: 940px)');
  const syncTopics = () => {
    topicsDrawer.open = !mq.matches;
  };
  syncTopics();
  mq.addEventListener('change', syncTopics);
}
const stepsToggle = one('[data-steps-toggle]');
if (stepsToggle) {
  const steps = all('#guide-steps > details.step');
  const syncStepsToggle = () => {
    const allOpen = steps.length > 0 && steps.every((d) => d.open);
    stepsToggle.textContent = allOpen ? 'Collapse all' : 'Expand all';
    stepsToggle.setAttribute('aria-pressed', String(allOpen));
  };
  stepsToggle.onclick = () => {
    const expand = !steps.every((d) => d.open);
    for (const d of steps) d.open = expand;
    syncStepsToggle();
  };
  for (const d of steps) d.addEventListener('toggle', syncStepsToggle);
  syncStepsToggle();
}
function revealHash(hash) {
  if (!hash || hash === '#') return;
  let id;
  try {
    id = decodeURIComponent(hash.slice(1));
  } catch {
    id = hash.slice(1);
  }
  const target = document.getElementById(id);
  if (!target) return;
  let opened = false;
  const more = target.querySelector(':scope > .entry-more');
  if (more) {
    opened = !more.open;
    more.open = true;
    delete more.dataset.matched;
  }
  let node = target;
  while (node) {
    if (node.tagName === 'DETAILS' && !node.open) {
      node.open = true;
      opened = true;
    }
    node = node.parentElement;
  }
  if (opened) target.scrollIntoView({ block: 'start' });
}
revealHash(location.hash);
window.addEventListener('hashchange', () => revealHash(location.hash));
window.addEventListener('popstate', () => revealHash(location.hash));
document.addEventListener('click', (e) => {
  const link = e.target.closest?.('a[href^="#"]');
  if (link) revealHash(link.getAttribute('href'));
});
let printClosed = [];
window.addEventListener('beforeprint', () => {
  printClosed = all('details:not([open])');
  for (const d of printClosed) d.open = true;
});
window.addEventListener('afterprint', () => {
  for (const d of printClosed) d.open = false;
  printClosed = [];
});
html.classList.add('enhanced');
// Arriving by the / key. The form is hidden until the line above, and a hidden field takes no focus.
if (location.hash === '#q') one('#search')?.elements.q.focus();
