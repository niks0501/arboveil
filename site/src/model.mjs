import data from '../.generated/data.json';
export const { stable, guides, pins, releases, limits, reviews, fixes, draft } = data;
export const base = '/arboveil/',
  repo = 'https://github.com/niks0501/arboveil';
export const topics = {
  '': 'First preview',
  'install/': 'Install',
  'guides/': 'How it works',
  'agents/': 'Agent workflows',
  'reference/': 'CLI reference',
  'reference/config/': 'TOML settings',
  'reference/json/': 'JSON responses',
  'troubleshooting/': 'Troubleshooting',
  'limits/': 'Limits',
  'whats-new/': 'What’s new',
  'search/': 'Search',
};
export const topicGroups = [
  ['Get started', ['install/', '']],
  ['Guides', ['guides/', 'agents/', 'troubleshooting/']],
  ['Reference', ['reference/', 'reference/config/', 'reference/json/']],
  ['Releases', ['limits/', 'whats-new/']],
];
export const slug = (s) =>
  s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-|-$/g, '');
export const guide = (g) =>
  ['routing', 'isolation', 'dependencies', 'lifecycle'].includes(g)
    ? 'guides/#' + g
    : g === 'quickstart'
      ? ''
      : g + '/';
export function fields(root) {
  const rows = [];
  function visit(node, path, required, variant = '') {
    if (node.$ref)
      node = node.$ref
        .slice(2)
        .split('/')
        .reduce((v, k) => v[k], root);
    if (node.oneOf) {
      node.oneOf.forEach((v, i) => visit(v, path, required, `${variant} ${i + 1}`.trim()));
      return;
    }
    const type = [node.type ?? 'any'].flat().join(' | ');
    const label = [
      type,
      node.const !== undefined ? `= ${JSON.stringify(node.const)}` : '',
      node.enum?.join(' / '),
      node.pattern,
      node.description,
    ]
      .filter(Boolean)
      .join(' · ');
    rows.push({
      path: path || 'Response',
      required,
      variant,
      label,
      id: slug(`${variant}-${path || 'root'}`) + (path.endsWith('[]') ? '-item' : ''),
    });
    for (const [key, n] of Object.entries(node.properties ?? {}))
      visit(n, path ? `${path}.${key}` : key, !!node.required?.includes(key), variant);
    if (node.items) visit(node.items, path + '[]', true, variant);
    if (typeof node.additionalProperties === 'object')
      visit(node.additionalProperties, path + '.<key>', false, variant);
  }
  visit(root, '', true);
  return rows;
}
