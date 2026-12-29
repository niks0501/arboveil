import { execFileSync } from 'node:child_process';
import assert from 'node:assert/strict';
import semver from 'semver';

export function readHistory(sources, cwd = process.cwd(), proposed) {
  function git(...args) {
    return execFileSync('git', ['--no-replace-objects', ...args], {
      cwd, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024, windowsHide: true
    }).trimEnd();
  }

  function diff(...revisions) {
    const fields = git('diff-tree', '--root', '-r', '-z', '--no-renames', '--no-commit-id',
      '--name-status', ...revisions, '--').split('\0');
    const files = [];
    for (let i = 0; i < fields.length - 1; i += 2) {
      files.push({ status: fields[i], path: fields[i + 1] });
    }
    return files;
  }

  assert.equal(git('rev-parse', '--is-shallow-repository'), 'false', 'fetch full history and tags');
  const snapshots = sources.map(({ version, sha, publishedAt, prerelease }) => {
    const normalized = semver.valid(version);
    assert(normalized && version === `v${normalized}`, `invalid release tag: ${version}`);
    assert.equal(prerelease, semver.prerelease(version) !== null, `${version}: prerelease flag`);
    assert.match(sha, /^[a-f0-9]{40}$/);
    const candidate = version === proposed && publishedAt === undefined;
    if (!candidate) {
      assert.match(publishedAt, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/);
      assert.equal(new Date(publishedAt).toISOString(), publishedAt.replace('Z', '.000Z'));
    }
    const ref = `refs/tags/${version}`;
    const untagged = candidate && !git('tag', '--list', version);
    const pin = git('rev-parse', '--verify', `${untagged ? sha : ref}^{commit}`);
    assert.equal(sha, pin, `${version}: moved tag or incorrect pin`);
    const ancestry = new Map(git('rev-list', '--parents', pin).split('\n').map(line => {
      const [commit, ...parents] = line.trim().split(' ');
      return [commit, parents];
    }));
    return { version, sha, prerelease, publishedAt, ancestry };
  });

  return snapshots.map(({ ancestry, ...release }) => {
    const { sha, prerelease, publishedAt, version } = release;
    // Stable readers need all changes since the previous stable, even after a release candidate.
    const base = snapshots.filter(s => s.publishedAt && (!publishedAt || s.publishedAt < publishedAt) && (prerelease || !s.prerelease)
      && semver.lt(s.version, version) && ancestry.has(s.sha))
      .sort((a, b) => semver.rcompare(a.version, b.version))[0];
    const commits = [];
    for (const [commit, parents] of ancestry) {
      if (base?.ancestry.has(commit)) continue;
      // Walk every parent above; a merge's delta against its first parent is integration evidence,
      // not another user-facing change for every commit brought in by the merge.
      const files = parents.length ? diff(parents[0], commit) : diff(commit);
      commits.push({ sha: commit, parents, files });
    }
    const files = base ? diff(base.sha, sha) : git('ls-tree', '-rz', '--name-only', '--full-tree', sha)
      .split('\0').slice(0, -1).map(path => ({ path, status: 'A' }));
    return { ...release, previous: base?.version ?? null, commits, files };
  });
}
