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
const theme = one('#theme');
function themeLabel() {
  const dark = getComputedStyle(html).colorScheme === 'dark';
  theme.textContent = dark ? 'Light' : 'Dark';
  theme.setAttribute('aria-label', `Use ${theme.textContent.toLowerCase()} theme`);
}
themeLabel();
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', themeLabel);
theme.onclick = () => {
  html.dataset.theme = theme.textContent.toLowerCase();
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
  link.textContent = heading.textContent;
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
  pre.before(button);
  pre.after(status);
}
if (one('#lab')) {
  const query = new URLSearchParams(location.search);
  const state = { mode: 'isolated', branch: 'auth', scene: 'health' };
  function render() {
    for (const key of Object.keys(state))
      for (const b of all(`[data-${key}]`))
        b.setAttribute('aria-pressed', String(b.dataset[key] === state[key]));
    one('#shared').hidden = state.mode !== 'shared';
    one('#isolated').hidden = state.mode === 'shared';
    const run = one(`[data-run="${state.branch}-${state.scene}"]`);
    for (const card of all('[data-branch]')) {
      const selected = card.dataset.branch === state.branch;
      const status = card.querySelector('.response');
      status.textContent = selected ? run.dataset.response : '200 /health';
      status.classList.toggle('bad', status.textContent.startsWith('500'));
      card.querySelector('.small').textContent =
        `${card.dataset.branch} database · ${selected && run.dataset.count === '1' ? '1 email' : '0 emails'}`;
    }
    for (const el of all('[data-run]')) el.hidden = el !== run;
  }
  for (const key of Object.keys(state))
    for (const b of all(`[data-${key}]`)) {
      if (query.get(key) === b.dataset[key]) state[key] = b.dataset[key];
      b.onclick = () => {
        state[key] = b.dataset[key];
        render();
      };
    }
  one('#separate').onclick = () => {
    state.mode = 'isolated';
    render();
    one('[data-mode="isolated"]').focus();
  };
  render();
}
if (one('#filters')) {
  const inputs = all('#filters input,#filters select');
  function filter() {
    let count = 0;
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
          (name === 'text'
            ? el.textContent.toLowerCase().includes(value.trim().toLowerCase())
            : data[name] === value),
      );
      if (!el.hidden) count++;
    }
    for (const section of all('[data-release]'))
      section.hidden = !section.querySelector('[data-filter]:not([hidden])');
    one('#count').textContent = count
      ? count === 1
        ? '1 match'
        : `${count} matches`
      : 'No matches. Reset filters to see everything.';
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
        const path = url.pathname.replace(/^\/arboveil\//, '').replace(/^v[0-9][^/]*\//, '');
        a.href = root + path.replace(/index\.html$/, '') + url.hash;
        a.textContent = hit.meta.title;
        const p = document.createElement('p');
        p.textContent = hit.excerpt.replace(/<\/?mark>/g, '');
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
