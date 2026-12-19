import first from './v0.1.0.json' with { type: 'json' };
import second from './v0.2.0.json' with { type: 'json' };
import sources from './sources.json' with { type: 'json' };

export function attachSources(notes, inventory) {
  return notes.map(release => {
    const source = inventory.find(s => s.version === release.version);
    if (!source) throw new Error(`No reviewed inventory for ${release.version}`);
    const { sha, previous, prerelease, commits } = source;
    const entries = release.entries.map(entry => {
      if ('commits' in entry || 'prs' in entry) {
        throw new Error(`${release.version} ${entry.id}: declare sources only in the inventory`);
      }
      const claims = commits.filter(c => c.changes.some(change => change.id === entry.id));
      const prs = new Set(claims.map(c => c.pr).filter(pr => pr !== null));
      return { ...entry, commits: claims.map(c => c.sha), prs: [...prs] };
    });
    return { ...release, sha, previous, prerelease, entries };
  });
}

export const releases = attachSources([second, first], sources);
