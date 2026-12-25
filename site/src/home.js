// The home page's replay, pull-apart, sleep dial and install tabs. Without this
// script the page already shows every state.
const one = (selector, within = document) => within.querySelector(selector);
const all = (selector, within = document) => [...within.querySelectorAll(selector)];
const SVG = 'http://www.w3.org/2000/svg';
const clamp = (n) => Math.min(1, Math.max(0, n));

export default function home() {
  const still = matchMedia('(prefers-reduced-motion: reduce)');
  replay(still);
  pull(still);
  sleep();
  install();
  night();
  videoOverlay();
}

// Arrow keys move between the buttons of one group.
function arrows(buttons, choose) {
  buttons.forEach((button, i) =>
    button.addEventListener('keydown', (e) => {
      const step = { ArrowRight: 1, ArrowLeft: -1 }[e.key];
      if (!step) return;
      e.preventDefault();
      const next = buttons[(i + step + buttons.length) % buttons.length];
      choose(next);
      next.focus();
    }),
  );
}

function replay(still) {
  const lab = one('#lab');
  const picks = all('button[data-branch]', lab);
  const scenes = all('button[data-scene]', lab);
  const svg = one('.wires', lab);
  const query = new URLSearchParams(location.search);
  const state = { branch: 'auth', scene: 'health' };
  for (const [key, buttons] of [['branch', picks], ['scene', scenes]])
    if (buttons.some((b) => b.dataset[key] === query.get(key))) state[key] = query.get(key);
  let painting = 0;

  function path(className, d) {
    const el = document.createElementNS(SVG, 'path');
    el.setAttribute('class', className);
    el.setAttribute('d', d);
    el.setAttribute('pathLength', '1');
    return el;
  }
  function wires() {
    const W = svg.clientWidth;
    const H = svg.clientHeight;
    if (!W) return;
    svg.setAttribute('viewBox', `0 0 ${W} ${H}`);
    const c = W / 2;
    const m = H * 0.5;
    const r = Math.min(22, H * 0.4);
    const route = (x) =>
      x === c ? `M${c} ${H}V-3` : `M${c} ${H}V${m + r}Q${c} ${m} ${c + Math.sign(x - c) * r} ${m}H${x - Math.sign(x - c) * r}Q${x} ${m} ${x} ${m - r}V-3`;
    const ends = [W / 6, c, (W * 5) / 6];
    svg.replaceChildren(
      ...[2, 0, 1].map((i) => path(`w w${i}${i < 2 ? ' wN' : ''}`, route(ends[i]))),
      ...[0, 1].map((i) => path(`run r${i}`, route(ends[i]))),
    );
    paint();
  }
  function selected() {
    return one(`[data-run="${state.branch}-${state.scene}"]`, lab);
  }
  function paint() {
    const run = selected();
    picks.forEach((pick, i) => {
      const chosen = pick.dataset.branch === state.branch;
      const status = one('.response', pick);
      status.textContent = chosen ? run.dataset.response : '200 /health';
      const bad = status.textContent.startsWith('500');
      status.classList.toggle('bad', bad);
      one('.prism', pick.parentElement).classList.toggle('bad', bad);
      one(`.w${i}`, svg)?.classList.toggle('badw', bad);
    });
    for (const card of all('[data-run]', lab)) card.hidden = card !== run;
    one('.addressed', lab).textContent = one(`[data-branch="${state.branch}"] .ad`, lab).textContent;
  }
  function press() {
    for (const [key, buttons] of [['branch', picks], ['scene', scenes]])
      for (const b of buttons) b.setAttribute('aria-pressed', String(b.dataset[key] === state[key]));
  }
  // The request runs up the wire, and the result lands when it arrives.
  function send() {
    press();
    clearTimeout(painting);
    for (const el of all('.run', svg)) el.classList.remove('go');
    if (still.matches) return paint();
    const i = picks.findIndex((p) => p.dataset.branch === state.branch);
    const run = one(`.r${i}`, svg);
    if (!run) return paint();
    run.getBoundingClientRect();
    run.classList.add('go');
    painting = setTimeout(paint, 430);
  }
  for (const b of picks) b.onclick = () => ((state.branch = b.dataset.branch), send());
  for (const b of scenes) b.onclick = () => ((state.scene = b.dataset.scene), send());
  arrows(picks, (b) => b.click());
  arrows(scenes, (b) => b.click());
  press();
  wires();
  paint();
  new ResizeObserver(wires).observe(svg);
  if (!still.matches) lab.classList.add('arrive');
  // Links made before the chapter existed still reach the shared-port comparison.
  // A frame later, once the script-only controls have taken their place above it.
  if (query.get('mode') === 'shared') requestAnimationFrame(() => one('#separate').scrollIntoView());
}

function pull(still) {
  const section = one('#separate');
  let queued = false;
  function scrolled() {
    queued = false;
    if (!section.classList.contains('moving')) return;
    const box = section.getBoundingClientRect();
    const at = clamp(-box.top / (box.height - innerHeight));
    const k = clamp((at - 0.16) / 0.46);
    section.style.setProperty('--p', String(k * k * (3 - 2 * k)));
    section.dataset.step = at < 0.27 ? '0' : at < 0.68 ? '1' : '2';
    section.dataset.mode = at < 0.27 ? 'shared' : 'isolated';
  }
  function mode() {
    const moving = !still.matches;
    section.classList.toggle('moving', moving);
    if (moving) return scrolled();
    section.style.removeProperty('--p');
    delete section.dataset.step;
    section.dataset.mode = 'isolated';
  }
  addEventListener('scroll', () => {
    if (queued) return;
    queued = true;
    requestAnimationFrame(scrolled);
  });
  addEventListener('resize', scrolled);
  still.addEventListener('change', mode);
  mode();
}

function sleep() {
  const input = one('#idle');
  const dial = input.closest('.dial');
  const output = one('output', dial);
  const state = one('.state', dial);
  const wake = one('[data-wake] span', dial);
  const prism = one('.night .prism');
  function draw() {
    const minutes = Number(input.value);
    const asleep = minutes >= 15;
    output.innerHTML = `${minutes}<small> min quiet</small>`;
    input.style.setProperty('--n', minutes);
    input.setAttribute('aria-valuetext', `${minutes} minutes, ${asleep ? 'asleep' : 'awake'}`);
    state.textContent = asleep ? 'auth is asleep' : 'auth is awake';
    state.className = asleep ? 'state muted' : 'state ok';
    wake.textContent = asleep ? 'Visit auth to wake it' : 'Visit auth';
    prism.classList.toggle('asleep', asleep);
  }
  input.oninput = draw;
  one('[data-wake]', dial).onclick = () => {
    input.value = '0';
    draw();
  };
  draw();
}

function install() {
  const tabs = all('.get [role="tab"]');
  const panels = all('[data-method]');
  function choose(tab) {
    for (const t of tabs) {
      t.setAttribute('aria-selected', String(t === tab));
      t.tabIndex = t === tab ? 0 : -1;
    }
    for (const panel of panels) {
      panel.hidden = panel.dataset.method !== tab.dataset.os;
      panel.setAttribute('role', 'tabpanel');
      panel.setAttribute('aria-labelledby', tab.id);
    }
  }
  for (const tab of tabs) tab.onclick = () => choose(tab);
  arrows(tabs, choose);
  // Phones have no package manager of their own, so they get the one for any system.
  const agent = navigator.userAgent;
  const os = /Android|iPhone|iPad/.test(agent) ? 'npm' : /Win/.test(agent) ? 'scoop' : /Mac|Linux/.test(agent) ? 'brew' : 'npm';
  choose(tabs.find((t) => t.dataset.os === os));
}

// The floating bar takes the dark tokens while it lies over the dark chapter.
function night() {
  const header = one('.site-header');
  const dark = one('.ch.night');
  function check() {
    const bar = header.getBoundingClientRect();
    const middle = bar.top + bar.height / 2;
    const box = dark.getBoundingClientRect();
    if (box.top <= middle && box.bottom >= middle) header.dataset.theme = 'dark';
    else delete header.dataset.theme;
  }
  addEventListener('scroll', check, { passive: true });
  check();
}

// Keep the video off the page until the visitor clicks the launch video link.
function videoOverlay() {
  const link = one('[data-video-open]');
  const dialog = one('#launch-video-dialog');
  if (!link || !dialog || !dialog.showModal) return;
  const video = one('video', dialog);
  const closeButton = one('[data-video-close]', dialog);
  link.addEventListener('click', (e) => {
    e.preventDefault();
    if (!video.src) video.src = video.dataset.src;
    dialog.showModal();
    video.play().catch(() => {});
  });
  closeButton.addEventListener('click', () => dialog.close());
  dialog.addEventListener('click', (e) => {
    if (e.target === dialog) dialog.close();
  });
  dialog.addEventListener('close', () => {
    video.pause();
    link.focus();
  });
}
