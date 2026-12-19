import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { appendFileSync, writeFileSync } from 'node:fs';

const repository = 'niks0501/arboveil';
const api = `https://api.github.com/repos/${repository}`;
export const hash = (text) => createHash('sha256').update(text).digest('hex');

// No dependencies or checkout of a release ref in either privileged job.
async function request(path, body) {
  const headers = { Accept: 'application/vnd.github+json' };
  if (process.env.GH_TOKEN) headers.Authorization = `Bearer ${process.env.GH_TOKEN}`;
  const response = await fetch(api + path, {
    headers,
    redirect: 'error',
    signal: AbortSignal.timeout(30000),
    ...(body && { method: 'POST', body: JSON.stringify(body) }),
  });
  assert(response.ok, `${path}: GitHub returned ${response.status}`);
  return response.status === 204 ? null : response.json();
}

async function pages(path) {
  const rows = [];
  for (let page = 1; ; page++) {
    const batch = await request(`${path}per_page=100&page=${page}`);
    assert(Array.isArray(batch), path);
    rows.push(...batch);
    if (batch.length < 100) return rows;
  }
}

function validate(tag, commit) {
  assert(
    /^v(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}(?:-(?:0|[1-9]\d*|[\dA-Za-z-]*[A-Za-z-][\dA-Za-z-]*)(?:\.(?:0|[1-9]\d*|[\dA-Za-z-]*[A-Za-z-][\dA-Za-z-]*))*)?$/.test(
      tag,
    ),
    'Expected vX.Y.Z or a prerelease',
  );
  assert(/^[0-9a-f]{40}$/.test(commit), 'Expected the published checkout commit');
}

async function resolve(tag, commit) {
  validate(tag, commit);
  const ref = await request(`/commits/refs%2Ftags%2F${tag}`);
  assert.equal(ref.sha, commit, `${tag}: moved tag or mismatched published checkout`);
}

export async function dispatch(tag, commit, send = request) {
  if (process.env.GITHUB_EVENT_NAME === 'push') {
    assert.equal(process.env.GITHUB_REF, `refs/tags/${tag}`);
    assert.equal(process.env.GITHUB_SHA, commit, 'Published checkout differs from tag push');
  }
  await resolve(tag, commit);
  const release = await request(`/releases/tags/${tag}`);
  assert(
    release.tag_name === tag &&
      !release.draft &&
      release.published_at &&
      release.prerelease === tag.includes('-'),
    `${tag}: check publication and prerelease label`,
  );
  const result = await send('/actions/workflows/docs-pages.yml/dispatches', {
    ref: 'main',
    inputs: { tag, commit },
    return_run_details: true,
  });
  const url = result?.html_url ?? `https://github.com/${repository}/actions/workflows/docs-pages.yml`;
  console.log(`Documentation: ${url}`);
  if (process.env.GITHUB_STEP_SUMMARY)
    appendFileSync(process.env.GITHUB_STEP_SUMMARY, `[Check documentation deployment](${url})\n`);
}

export async function snapshot(tag, commit, head) {
  assert.equal(process.env.GITHUB_REF, 'refs/heads/main', 'Only main can promote documentation');
  assert.equal((await request('/commits/main')).sha, head, 'Stale main checkout; dispatch again on main');
  validate(tag, commit);
  const result = await collect(head);
  assert(Object.hasOwn(result.data.pins, tag), `${tag}: not published`);
  assert.equal(result.data.pins[tag], commit, `${tag}: incorrect dispatch commit`);
  return result;
}

async function collect(head) {
  const releases = (await pages('/releases?')).filter((r) => !r.draft);
  const pins = {};
  for (const release of releases) {
    const name = release.tag_name;
    validate(name, head);
    const sha = (await request(`/commits/refs%2Ftags%2F${name}`)).sha;
    validate(name, sha);
    pins[name] = sha;
    assert(release.assets.length < 100, `${name}: review asset pagination`);
  }
  const pulls = (await pages('/pulls?state=closed&'))
    .filter((p) => p.merged_at)
    .map(({ number, merged_at, merge_commit_sha }) => ({ number, merged_at, merge_commit_sha }))
    .sort((a, b) => a.number - b.number);
  // Ignore download counts and viewer-specific fields, not replacement uploads or edited notes.
  const data = {
    head,
    pins,
    pulls,
    releases: releases
      .map((r) => ({
        tag_name: r.tag_name,
        published_at: r.published_at,
        prerelease: r.prerelease,
        draft: r.draft,
        id: r.id,
        body: r.body,
        assets: r.assets
          .map(({ id, name, digest, size, state, browser_download_url }) => ({
            id,
            name,
            digest,
            size,
            state,
            browser_download_url,
          }))
          .sort((a, b) => a.id - b.id),
      }))
      .sort((a, b) => a.id - b.id),
  };
  return { data, stamp: hash(JSON.stringify(data)) };
}

if (import.meta.main) {
  const { TAG, COMMIT, GITHUB_SHA, GITHUB_OUTPUT, STAMP } = process.env;
  const [mode, path] = process.argv.slice(2);
  assert.equal(process.env.GITHUB_REPOSITORY, repository);
  if (mode === 'draft') writeFileSync(path, JSON.stringify((await collect(GITHUB_SHA)).data));
  else if (mode === 'dispatch') await dispatch(TAG, COMMIT);
  else {
    const { data, stamp } = await snapshot(TAG, COMMIT, GITHUB_SHA);
    if (mode === 'collect') {
      writeFileSync(path, JSON.stringify(data));
      appendFileSync(GITHUB_OUTPUT, `stamp=${stamp}\n`);
    } else {
      assert.equal(mode, 'recheck');
      assert.equal(stamp, STAMP, 'Release inputs changed during build; retry docs on main');
    }
    console.log(`${mode} ${TAG}: ${Object.keys(data.pins).length} published releases, ${stamp}`);
  }
}
