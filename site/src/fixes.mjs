// One commit can carry several release entries; a fix that names its entry belongs to that one only.
export const fixesEntry = (fix, entry) =>
  entry.commits.includes(fix.commit) && (!fix.entry || fix.entry === entry.id);
